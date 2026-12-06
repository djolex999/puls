package check

import (
	"context"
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
	if !strings.Contains(got.Err, "context deadline exceeded") {
		t.Errorf("Err = %q, want it to mention the deadline", got.Err)
	}
}

func TestCheckAllPreservesYAMLOrder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			time.Sleep(60 * time.Millisecond)
		case "/medium":
			time.Sleep(30 * time.Millisecond)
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

	got := CheckAll(context.Background(), srv.Client(), cfg)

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
