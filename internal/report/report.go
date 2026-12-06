// Package report renders check results as a human-readable table or as JSON.
//
// It knows nothing about HTTP: internal/check produces []check.Result and this
// package only decides how to print it and what exit code the run deserves.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"text/tabwriter"

	"github.com/djolex999/probe/internal/check"
)

// Table writes results as an aligned table.
//
// Columns NAME, STATUS, CODE, LATENCY, DNS and TLS DAYS are always present.
// ATTEMPTS is added only when at least one site needed a retry, and ERR only
// when at least one site has a failure reason. WHY the conditional columns:
// an all-healthy run stays narrow, while a failure still explains itself
// instead of hiding the reason in a separate log line.
//
// Missing values use "-": a zero status code means the request never got a
// response, and a negative TLS day count means the check used plain HTTP.
func Table(w io.Writer, results []check.Result) error {
	showAttempts := false
	showErr := false
	for _, r := range results {
		if r.Attempts > 1 {
			showAttempts = true
		}
		if r.Err != "" {
			showErr = true
		}
	}

	// WHY tabwriter: it buffers every line and pads each cell to the widest
	// value in its column, which is exactly the alignment the spec asks for.
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	header := "NAME\tSTATUS\tCODE\tLATENCY\tDNS\tTLS DAYS"
	if showAttempts {
		header += "\tATTEMPTS"
	}
	if showErr {
		header += "\tERR"
	}
	if _, err := fmt.Fprintln(tw, header); err != nil {
		return err
	}

	for _, r := range results {
		code := "-"
		if r.StatusCode != 0 {
			code = strconv.Itoa(r.StatusCode)
		}

		tlsDays := "-"
		if r.TLSDaysLeft >= 0 {
			tlsDays = strconv.Itoa(r.TLSDaysLeft)
		}

		row := fmt.Sprintf("%s\t%s\t%s\t%dms\t%dms\t%s",
			r.Name,
			r.Status,
			code,
			r.Latency.Milliseconds(),
			r.DNS.Milliseconds(),
			tlsDays,
		)

		if showAttempts {
			row += "\t" + strconv.Itoa(r.Attempts)
		}
		if showErr {
			errText := r.Err
			if errText == "" {
				errText = "-"
			}
			row += "\t" + errText
		}

		if _, err := fmt.Fprintln(tw, row); err != nil {
			return err
		}
	}

	// WHY the error is checked here: tabwriter buffers writes, so the
	// underlying writer only reports its error when the buffer is flushed.
	return tw.Flush()
}

// jsonResult is the wire shape of one result.
//
// WHY a separate private DTO instead of encoding check.Result directly:
// check.Result stores latency and DNS as time.Duration, and encoding/json
// writes a Duration as an integer number of nanoseconds even though its tags
// say latency_ms and dns_ms. This struct converts both fields to milliseconds,
// which keeps the JSON contract correct without changing the check package.
type jsonResult struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	Status      string `json:"status"`
	StatusCode  int    `json:"status_code"`
	LatencyMS   int64  `json:"latency_ms"`
	DNSMS       int64  `json:"dns_ms"`
	TLSDaysLeft int    `json:"tls_days_left"`
	Err         string `json:"err,omitempty"`
	Attempts    int    `json:"attempts"`
}

// JSON writes results as one indented JSON array with stable snake_case keys.
//
// Durations are integer milliseconds. An empty or nil input still produces
// "[]", never "null", so a caller can always range over the decoded value.
func JSON(w io.Writer, results []check.Result) error {
	// WHY make with a length of zero: encoding a nil slice would emit null.
	out := make([]jsonResult, 0, len(results))
	for _, r := range results {
		out = append(out, jsonResult{
			Name:        r.Name,
			URL:         r.URL,
			Status:      string(r.Status),
			StatusCode:  r.StatusCode,
			LatencyMS:   r.Latency.Milliseconds(),
			DNSMS:       r.DNS.Milliseconds(),
			TLSDaysLeft: r.TLSDaysLeft,
			Err:         r.Err,
			Attempts:    r.Attempts,
		})
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// ExitCode returns 1 when any result failed and 0 when every site is ok or
// slow. A bad config or bad usage never reaches this function; main uses 2 for
// those before any check runs.
func ExitCode(results []check.Result) int {
	for _, r := range results {
		if r.Status == check.StatusFail {
			return 1
		}
	}
	return 0
}
