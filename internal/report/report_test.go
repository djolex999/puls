package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/djolex999/probe/internal/check"
)

// fieldsOf splits a report line on whitespace. Header cells like "TLS DAYS"
// deliberately contain one space, so callers compare the joined slice rather
// than relying on a fixed cell count.
func fieldsOf(line string) []string {
	return strings.Fields(line)
}

// equalFields reports whether got and want contain the same words in order.
func equalFields(got, want []string) bool {
	return strings.Join(got, " ") == strings.Join(want, " ")
}

func TestTable(t *testing.T) {
	results := []check.Result{
		{
			Name:        "api",
			Status:      check.StatusOK,
			StatusCode:  200,
			Latency:     1500 * time.Millisecond,
			DNS:         12 * time.Millisecond,
			TLSDaysLeft: 90,
			Attempts:    1,
		},
		{
			Name:        "down",
			Status:      check.StatusFail,
			StatusCode:  500,
			Latency:     250 * time.Millisecond,
			DNS:         0,
			TLSDaysLeft: -1,
			Err:         "got HTTP 500, want 200",
			Attempts:    2,
		},
	}

	var buf bytes.Buffer
	if err := Table(&buf, results); err != nil {
		t.Fatalf("Table() error = %v", err)
	}

	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 1+len(results) {
		t.Fatalf("Table() wrote %d lines, want %d:\n%s", len(lines), 1+len(results), buf.String())
	}

	// Both optional columns appear because one row retried and one row failed.
	wantHeader := []string{"NAME", "STATUS", "CODE", "LATENCY", "DNS", "TLS", "DAYS", "ATTEMPTS", "ERR"}
	if got := fieldsOf(lines[0]); !equalFields(got, wantHeader) {
		t.Errorf("header = %q, want %q", strings.Join(got, " "), strings.Join(wantHeader, " "))
	}

	// The healthy row has no error, so its ERR cell is the "-" placeholder.
	wantFirst := []string{"api", "ok", "200", "1500ms", "12ms", "90", "1", "-"}
	if got := fieldsOf(lines[1]); !equalFields(got, wantFirst) {
		t.Errorf("first row = %q, want %q", strings.Join(got, " "), strings.Join(wantFirst, " "))
	}

	// The error text contains spaces, so check the fixed columns first and
	// then that the whole message made it into the row.
	wantSecond := []string{"down", "fail", "500", "250ms", "0ms", "-", "2"}
	gotSecond := fieldsOf(lines[2])
	if len(gotSecond) < len(wantSecond) || !equalFields(gotSecond[:len(wantSecond)], wantSecond) {
		t.Errorf("second row = %q, want it to start with %q", strings.Join(gotSecond, " "), strings.Join(wantSecond, " "))
	}
	if !strings.Contains(lines[2], "got HTTP 500, want 200") {
		t.Errorf("second row = %q, want it to contain the error reason", lines[2])
	}
}

func TestTableOmitsOptionalColumns(t *testing.T) {
	results := []check.Result{{
		Name:        "only",
		Status:      check.StatusOK,
		StatusCode:  200,
		Latency:     time.Millisecond,
		DNS:         0,
		TLSDaysLeft: 30,
		Attempts:    1,
	}}

	var buf bytes.Buffer
	if err := Table(&buf, results); err != nil {
		t.Fatalf("Table() error = %v", err)
	}

	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("Table() wrote %d lines, want 2:\n%s", len(lines), buf.String())
	}

	header := lines[0]
	if !strings.Contains(header, "TLS DAYS") {
		t.Errorf("header = %q, want a TLS DAYS column", header)
	}
	if strings.Contains(header, "ATTEMPTS") {
		t.Errorf("header = %q, want no ATTEMPTS column when nothing retried", header)
	}
	if strings.Contains(header, "ERR") {
		t.Errorf("header = %q, want no ERR column when there are no errors", header)
	}
}

func TestJSON(t *testing.T) {
	results := []check.Result{
		{
			Name:        "api",
			URL:         "https://example.com",
			Status:      check.StatusOK,
			StatusCode:  200,
			Latency:     1500 * time.Millisecond,
			DNS:         12 * time.Millisecond,
			TLSDaysLeft: 90,
			Attempts:    1,
		},
		{
			Name:        "broken",
			URL:         "https://broken.example.com",
			Status:      check.StatusFail,
			StatusCode:  500,
			Latency:     250 * time.Millisecond,
			DNS:         0,
			TLSDaysLeft: -1,
			Err:         "got HTTP 500, want 200",
			Attempts:    2,
		},
	}

	var buf bytes.Buffer
	if err := JSON(&buf, results); err != nil {
		t.Fatalf("JSON() error = %v", err)
	}

	trimmed := strings.TrimSpace(buf.String())
	if !strings.HasPrefix(trimmed, "[") {
		t.Fatalf("JSON() did not write one array: %q", trimmed)
	}

	var got []map[string]any
	if err := json.Unmarshal([]byte(trimmed), &got); err != nil {
		t.Fatalf("JSON() output does not parse: %v\n%s", err, trimmed)
	}
	if len(got) != len(results) {
		t.Fatalf("decoded %d results, want %d", len(got), len(results))
	}

	first := got[0]
	if first["name"] != "api" {
		t.Errorf("name = %v, want api", first["name"])
	}
	if first["url"] != "https://example.com" {
		t.Errorf("url = %v, want https://example.com", first["url"])
	}
	if first["status"] != "ok" {
		t.Errorf("status = %v, want ok", first["status"])
	}
	if first["status_code"] != float64(200) {
		t.Errorf("status_code = %v, want 200", first["status_code"])
	}
	// 1500 milliseconds, not 1.5e9 nanoseconds: this is the bug the DTO avoids.
	if first["latency_ms"] != float64(1500) {
		t.Errorf("latency_ms = %v, want 1500", first["latency_ms"])
	}
	if first["dns_ms"] != float64(12) {
		t.Errorf("dns_ms = %v, want 12", first["dns_ms"])
	}
	if first["tls_days_left"] != float64(90) {
		t.Errorf("tls_days_left = %v, want 90", first["tls_days_left"])
	}
	if first["attempts"] != float64(1) {
		t.Errorf("attempts = %v, want 1", first["attempts"])
	}
	if _, ok := first["err"]; ok {
		t.Errorf("err = %v, want the field omitted for a healthy result", first["err"])
	}

	second := got[1]
	if second["status"] != "fail" {
		t.Errorf("status = %v, want fail", second["status"])
	}
	if second["err"] != "got HTTP 500, want 200" {
		t.Errorf("err = %v, want the failure reason", second["err"])
	}
	if second["tls_days_left"] != float64(-1) {
		t.Errorf("tls_days_left = %v, want -1 for plain HTTP", second["tls_days_left"])
	}
}

func TestJSONEmptyResults(t *testing.T) {
	var buf bytes.Buffer
	if err := JSON(&buf, nil); err != nil {
		t.Fatalf("JSON() error = %v", err)
	}

	if got := strings.TrimSpace(buf.String()); got != "[]" {
		t.Errorf("JSON(nil) = %q, want []", got)
	}
}

func TestExitCode(t *testing.T) {
	allHealthy := []check.Result{
		{Status: check.StatusOK},
		{Status: check.StatusSlow},
	}
	oneFail := []check.Result{
		{Status: check.StatusOK},
		{Status: check.StatusFail},
		{Status: check.StatusSlow},
	}
	onlyFail := []check.Result{
		{Status: check.StatusFail},
	}

	tests := []struct {
		name    string
		results []check.Result
		want    int
	}{
		{name: "no results", results: nil, want: 0},
		{name: "all ok and slow", results: allHealthy, want: 0},
		{name: "one fail among healthy sites", results: oneFail, want: 1},
		{name: "only a fail", results: onlyFail, want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExitCode(tt.results); got != tt.want {
				t.Errorf("ExitCode() = %d, want %d", got, tt.want)
			}
		})
	}
}
