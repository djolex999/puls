// Package check probes every configured site and classifies the outcome as
// ok, slow or fail.
//
// It owns the network side of probe: config holds what to check, check makes
// the requests, and internal/report turns the results into output.
package check

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"

	"github.com/djolex999/probe/internal/config"
)

// Status is the health classification of one site check.
type Status string

const (
	// StatusOK means the expected status arrived before slowLatency and the
	// TLS certificate is not about to expire.
	StatusOK Status = "ok"

	// StatusSlow means the site was healthy but the first byte took longer
	// than slowLatency.
	StatusSlow Status = "slow"

	// StatusFail means the request errored, the status was unexpected, or the
	// TLS certificate expires too soon.
	StatusFail Status = "fail"
)

const (
	// slowLatency is the first-byte threshold above which a healthy site is
	// reported as slow.
	slowLatency = 2 * time.Second

	// minTLSDays is the certificate lifetime, in days, below which a site
	// fails.
	minTLSDays = 14

	// maxAttempts is one initial request plus one retry.
	maxAttempts = 2
)

// retryDelay is the pause before the single retry.
//
// WHY it is a package variable: tests shorten it so a retry test does not
// really sleep for half a second. Production code never changes it.
var retryDelay = 500 * time.Millisecond

// Result is the outcome of checking one site.
//
// Status is the health classification; the other fields are copied from the
// request or the response. Every failure fills Err with a printable reason,
// including a wrong status or an expiring certificate, not just transport
// errors. TLSDaysLeft is -1 for plain HTTP, and Attempts is 1 or 2.
//
// JSON note: the latency_ms and dns_ms tags follow the spec's names, but
// encoding/json writes a time.Duration as an integer number of nanoseconds.
// internal/report must convert those two fields to milliseconds before
// encoding (or encode its own DTO) if the JSON output should really be in ms.
type Result struct {
	Name        string        `json:"name"`
	URL         string        `json:"url"`
	Status      Status        `json:"status"`
	StatusCode  int           `json:"status_code"`
	Latency     time.Duration `json:"latency_ms"`
	DNS         time.Duration `json:"dns_ms"`
	TLSDaysLeft int           `json:"tls_days_left"`
	Err         string        `json:"err,omitempty"`
	Attempts    int           `json:"attempts"`
}

// Check probes one site and returns its result.
//
// Each attempt gets its own context.WithTimeout. WHY: the deadline then covers
// DNS, connect, TLS and waiting for the first byte, and a caller can cancel
// the whole check through ctx. http.Client.Timeout would be shared by every
// site using the client and the caller could not cancel it.
func Check(ctx context.Context, client *http.Client, site config.Site, timeout time.Duration) Result {
	attempts := 0
	var last attemptResult

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		attempts = attempt
		last = checkOnce(ctx, client, site.URL, timeout)

		if !last.retryable || attempt == maxAttempts || ctx.Err() != nil {
			break
		}

		// WHY: the retry pause listens to ctx so a cancelled check does not
		// wait out the delay before returning.
		timer := time.NewTimer(retryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return last.result(site, attempts)
		case <-timer.C:
		}
	}

	return last.result(site, attempts)
}

// checkOnce performs one HTTP attempt.
func checkOnce(ctx context.Context, client *http.Client, url string, timeout time.Duration) attemptResult {
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		dnsStart  time.Time
		dns       time.Duration
		firstByte time.Time
	)
	trace := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { dnsStart = time.Now() },
		DNSDone: func(httptrace.DNSDoneInfo) {
			if !dnsStart.IsZero() {
				dns = time.Since(dnsStart)
			}
		},
		GotFirstResponseByte: func() { firstByte = time.Now() },
	}

	req, err := http.NewRequestWithContext(
		httptrace.WithClientTrace(attemptCtx, trace),
		http.MethodGet,
		url,
		nil,
	)
	if err != nil {
		// WHY: a request that cannot even be built fails the same way on every
		// attempt, so retrying it would only add delay.
		return attemptResult{tlsDays: -1, err: err}
	}

	start := time.Now()
	resp, err := client.Do(req)

	latency := time.Duration(0)
	if !firstByte.IsZero() {
		latency = firstByte.Sub(start)
	}

	if err != nil {
		// WHY: any transport error, including a per-attempt timeout, gets the
		// one retry; a cancelled parent context stops the loop before the wait.
		return attemptResult{latency: latency, dns: dns, tlsDays: -1, err: err, retryable: true}
	}
	// WHY: a probe never needs the body, and closing without draining is
	// enough for a one-shot check; the connection does not need to be reused.
	defer resp.Body.Close()

	tlsDays := -1
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		tlsDays = int(time.Until(resp.TLS.PeerCertificates[0].NotAfter).Hours() / 24)
	}

	return attemptResult{
		statusCode: resp.StatusCode,
		latency:    latency,
		dns:        dns,
		tlsDays:    tlsDays,
		// WHY: a 5xx is often transient, while a 4xx means the request itself
		// is wrong and repeating it cannot help.
		retryable: resp.StatusCode >= http.StatusInternalServerError,
	}
}

// attemptResult is what one HTTP attempt produced. Check keeps it so the last
// attempt can be classified once, after the retry loop.
type attemptResult struct {
	statusCode int
	latency    time.Duration
	dns        time.Duration
	tlsDays    int
	err        error
	retryable  bool
}

// result classifies the last attempt as ok, slow or fail.
func (a attemptResult) result(site config.Site, attempts int) Result {
	res := Result{
		Name:        site.Name,
		URL:         site.URL,
		StatusCode:  a.statusCode,
		Latency:     a.latency,
		DNS:         a.dns,
		TLSDaysLeft: a.tlsDays,
		Attempts:    attempts,
	}

	switch {
	case a.err != nil:
		res.Status = StatusFail
		res.Err = a.err.Error()
	case a.statusCode != site.ExpectStatus:
		res.Status = StatusFail
		res.Err = fmt.Sprintf("got HTTP %d, want %d", a.statusCode, site.ExpectStatus)
	case res.TLSDaysLeft >= 0 && res.TLSDaysLeft < minTLSDays:
		// WHY: a certificate that expires in under two weeks is a failure even
		// if the site answers correctly today.
		res.Status = StatusFail
		res.Err = fmt.Sprintf("TLS certificate expires in %d days", res.TLSDaysLeft)
	case a.latency > slowLatency:
		res.Status = StatusSlow
	default:
		res.Status = StatusOK
	}

	return res
}

// CheckAll checks every site in cfg concurrently and returns the results in
// the same order as cfg.Sites.
func CheckAll(ctx context.Context, client *http.Client, cfg *config.Config) []Result {
	results := make([]Result, len(cfg.Sites))
	var wg sync.WaitGroup

	for i, site := range cfg.Sites {
		wg.Add(1)
		// WHY a goroutine per site: the checks are independent, so running
		// them in sequence would simply add their latencies together.
		go func(i int, site config.Site) {
			defer wg.Done()
			results[i] = Check(ctx, client, site, cfg.Timeout)
		}(i, site)
	}

	// WHY no mutex: goroutine i writes only results[i], and distinct slice
	// elements are distinct memory. The WaitGroup only waits; it does not
	// protect a shared value.
	wg.Wait()

	return results
}
