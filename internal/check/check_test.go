package check

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djolex999/probe/internal/config"
)

// useFastRetry shortens the retry pause for one test and restores it after.
//
// Tests that call it must not run in parallel: retryDelay is package state.
func useFastRetry(t *testing.T) {
	t.Helper()

	previous := retryDelay
	retryDelay = time.Millisecond
	t.Cleanup(func() { retryDelay = previous })
}

func TestCheckStatus(t *testing.T) {
	tests := []struct {
		name         string
		code         int
		expect       int
		wantStatus   Status
		wantCode     int
		wantAttempts int
		wantTLSDays  int
		wantErr      bool
	}{
		{
			name:         "200 is ok",
			code:         http.StatusOK,
			expect:       http.StatusOK,
			wantStatus:   StatusOK,
			wantCode:     http.StatusOK,
			wantAttempts: 1,
			wantTLSDays:  -1,
		},
		{
			name:         "404 fails without a retry",
			code:         http.StatusNotFound,
			expect:       http.StatusOK,
			wantStatus:   StatusFail,
			wantCode:     http.StatusNotFound,
			wantAttempts: 1,
			wantTLSDays:  -1,
			wantErr:      true,
		},
		{
			name:         "wrong expected status fails",
			code:         http.StatusOK,
			expect:       http.StatusCreated,
			wantStatus:   StatusFail,
			wantCode:     http.StatusOK,
			wantAttempts: 1,
			wantTLSDays:  -1,
			wantErr:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(tt.code)
			}))
			defer srv.Close()

			got := Check(context.Background(), srv.Client(), config.Site{
				Name:         "test",
				URL:          srv.URL,
				ExpectStatus: tt.expect,
			}, time.Second)

			if got.Status != tt.wantStatus {
				t.Errorf("Status = %q, want %q (err %q)", got.Status, tt.wantStatus, got.Err)
			}
			if got.StatusCode != tt.wantCode {
				t.Errorf("StatusCode = %d, want %d", got.StatusCode, tt.wantCode)
			}
			if got.Attempts != tt.wantAttempts {
				t.Errorf("Attempts = %d, want %d", got.Attempts, tt.wantAttempts)
			}
			if seen := int(hits.Load()); seen != tt.wantAttempts {
				t.Errorf("server saw %d requests, want %d", seen, tt.wantAttempts)
			}
			if got.TLSDaysLeft != tt.wantTLSDays {
				t.Errorf("TLSDaysLeft = %d, want %d", got.TLSDaysLeft, tt.wantTLSDays)
			}
			if tt.wantErr && got.Err == "" {
				t.Error("Err is empty, want a failure reason")
			}
			if !tt.wantErr && got.Err != "" {
				t.Errorf("Err = %q, want empty", got.Err)
			}
		})
	}
}

func TestCheckRetriesOnServerError(t *testing.T) {
	useFastRetry(t)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	got := Check(context.Background(), srv.Client(), config.Site{
		Name:         "broken",
		URL:          srv.URL,
		ExpectStatus: http.StatusOK,
	}, time.Second)

	if got.Status != StatusFail {
		t.Fatalf("Status = %q, want %q", got.Status, StatusFail)
	}
	if got.StatusCode != http.StatusInternalServerError {
		t.Errorf("StatusCode = %d, want %d", got.StatusCode, http.StatusInternalServerError)
	}
	if got.Attempts != 2 {
		t.Errorf("Attempts = %d, want 2", got.Attempts)
	}
	if seen := int(hits.Load()); seen != 2 {
		t.Errorf("server saw %d requests, want 2", seen)
	}
	if got.Err == "" {
		t.Error("Err is empty, want the 500 failure reason")
	}
}

func TestCheckRetriesOnConnectionError(t *testing.T) {
	useFastRetry(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	url := srv.URL
	srv.Close()

	got := Check(context.Background(), &http.Client{}, config.Site{
		Name:         "closed",
		URL:          url,
		ExpectStatus: http.StatusOK,
	}, time.Second)

	if got.Status != StatusFail {
		t.Fatalf("Status = %q, want %q", got.Status, StatusFail)
	}
	if got.Attempts != 2 {
		t.Errorf("Attempts = %d, want 2", got.Attempts)
	}
	if got.Err == "" {
		t.Error("Err is empty, want the connection error")
	}
}

func TestCheckSucceedsAfterRetry(t *testing.T) {
	useFastRetry(t)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	got := Check(context.Background(), srv.Client(), config.Site{
		Name:         "flaky",
		URL:          srv.URL,
		ExpectStatus: http.StatusOK,
	}, time.Second)

	if got.Status != StatusOK {
		t.Fatalf("Status = %q, want %q (err %q)", got.Status, StatusOK, got.Err)
	}
	if got.StatusCode != http.StatusOK {
		t.Errorf("StatusCode = %d, want %d", got.StatusCode, http.StatusOK)
	}
	if got.Attempts != 2 {
		t.Errorf("Attempts = %d, want 2", got.Attempts)
	}
	if seen := int(hits.Load()); seen != 2 {
		t.Errorf("server saw %d requests, want 2", seen)
	}
}

func TestCheckTimeout(t *testing.T) {
	useFastRetry(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Waiting on the request context lets the handler return as soon as the
		// client times out, so srv.Close does not wait for the long sleep.
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()

	start := time.Now()
	got := Check(context.Background(), srv.Client(), config.Site{
		Name:         "sleepy",
		URL:          srv.URL,
		ExpectStatus: http.StatusOK,
	}, 50*time.Millisecond)
	elapsed := time.Since(start)

	if elapsed > 2*time.Second {
		t.Fatalf("Check() took %v, want it to stop at the timeout", elapsed)
	}
	if got.Status != StatusFail {
		t.Fatalf("Status = %q, want %q", got.Status, StatusFail)
	}
	if got.Attempts != 2 {
		t.Errorf("Attempts = %d, want 2", got.Attempts)
	}
	if !strings.Contains(got.Err, "context deadline exceeded") {
		t.Errorf("Err = %q, want it to mention the deadline", got.Err)
	}
}

func TestCheckAllPreservesYAMLOrder(t *testing.T) {
	const (
		slowDelay   = 250 * time.Millisecond
		mediumDelay = 150 * time.Millisecond
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			time.Sleep(slowDelay)
		case "/medium":
			time.Sleep(mediumDelay)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &config.Config{
		Timeout: time.Second,
		Sites: []config.Site{
			{Name: "slow", URL: srv.URL + "/slow", ExpectStatus: http.StatusOK},
			{Name: "medium", URL: srv.URL + "/medium", ExpectStatus: http.StatusOK},
			{Name: "fast", URL: srv.URL + "/fast", ExpectStatus: http.StatusOK},
		},
	}

	start := time.Now()
	got := CheckAll(context.Background(), srv.Client(), cfg)
	elapsed := time.Since(start)

	// WHY: checking sequentially would take the sum of the delays; finishing
	// well below that proves the goroutines ran concurrently. The margin is
	// large enough to stay stable under -race and still far below the sum.
	sum := slowDelay + mediumDelay
	if elapsed >= sum-75*time.Millisecond {
		t.Errorf("CheckAll() took %v, want clearly under %v (the sum of the delays)", elapsed, sum)
	}

	if len(got) != len(cfg.Sites) {
		t.Fatalf("len(results) = %d, want %d", len(got), len(cfg.Sites))
	}
	want := []string{"slow", "medium", "fast"}
	for i, name := range want {
		if got[i].Name != name {
			t.Errorf("results[%d].Name = %q, want %q", i, got[i].Name, name)
		}
		if got[i].Status != StatusOK {
			t.Errorf("results[%d].Status = %q, want %q", i, got[i].Status, StatusOK)
		}
	}
}

func TestCheckTLSDaysLeft(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	got := Check(context.Background(), srv.Client(), config.Site{
		Name:         "tls",
		URL:          srv.URL,
		ExpectStatus: http.StatusOK,
	}, time.Second)

	if got.Status != StatusOK {
		t.Fatalf("Status = %q, want %q (err %q)", got.Status, StatusOK, got.Err)
	}
	want := int(time.Until(srv.Certificate().NotAfter).Hours() / 24)
	if got.TLSDaysLeft != want {
		t.Errorf("TLSDaysLeft = %d, want %d", got.TLSDaysLeft, want)
	}
	if got.TLSDaysLeft <= 0 {
		t.Errorf("TLSDaysLeft = %d, want a positive number of days", got.TLSDaysLeft)
	}
}

func TestCheckSlowWhenFirstByteExceedsThreshold(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// WHY a real sleep just over the threshold: the alternative is making
		// slowLatency a package variable, which would change production code
		// only for a test. Sleeping 100ms past the boundary keeps the test near
		// 2.1s (well under the 3s budget) while proving it is crossed.
		time.Sleep(slowLatency + 100*time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	got := Check(context.Background(), srv.Client(), config.Site{
		Name:         "slow",
		URL:          srv.URL,
		ExpectStatus: http.StatusOK,
	}, slowLatency+2*time.Second)

	if got.Status != StatusSlow {
		t.Fatalf("Status = %q, want %q (err %q, latency %v)", got.Status, StatusSlow, got.Err, got.Latency)
	}
	if got.StatusCode != http.StatusOK {
		t.Errorf("StatusCode = %d, want %d", got.StatusCode, http.StatusOK)
	}
	if got.Err != "" {
		t.Errorf("Err = %q, want empty", got.Err)
	}
}

// shortLivedCert returns a self-signed server certificate that expires after
// days days, plus a pool that trusts it.
//
// WHY generate one: httptest's built-in certificate is valid for decades, so
// it can never exercise the "expires soon" branch.
func shortLivedCert(t *testing.T, days int) (tls.Certificate, *x509.CertPool) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	template := new(x509.Certificate)
	template.SerialNumber = big.NewInt(1)
	template.Subject = pkix.Name{CommonName: "probe test"}
	template.NotBefore = time.Now().Add(-time.Hour)
	template.NotAfter = time.Now().Add(time.Duration(days) * 24 * time.Hour)
	template.KeyUsage = x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign
	template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	template.BasicConstraintsValid = true
	template.IsCA = true
	template.DNSNames = []string{"localhost"}
	template.IPAddresses = []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(leaf)

	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
	}, roots
}

func TestCheckFailsWhenTLSCertExpiresSoon(t *testing.T) {
	cert, roots := shortLivedCert(t, 5)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()

	// WHY a custom client: the httptest client trusts its own generated
	// certificate, not the one made above.
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots},
	}}

	got := Check(context.Background(), client, config.Site{
		Name:         "expiring",
		URL:          srv.URL,
		ExpectStatus: http.StatusOK,
	}, time.Second)

	if got.Status != StatusFail {
		t.Fatalf("Status = %q, want %q (err %q, days left %d)", got.Status, StatusFail, got.Err, got.TLSDaysLeft)
	}
	if !strings.Contains(got.Err, "TLS certificate expires in") {
		t.Errorf("Err = %q, want the expiring-certificate reason", got.Err)
	}
	if got.TLSDaysLeft < 0 || got.TLSDaysLeft >= minTLSDays {
		t.Errorf("TLSDaysLeft = %d, want a value under %d", got.TLSDaysLeft, minTLSDays)
	}
}
