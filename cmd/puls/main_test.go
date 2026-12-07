package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/djolex999/puls/internal/notify"
)

// writeConfig writes body to a fresh sites.yaml inside t.TempDir and returns
// its path, so every test case owns its file and nothing is left behind.
func writeConfig(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "sites.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return path
}

// configWithSite builds a minimal valid config pointing at url.
func configWithSite(url string) string {
	return fmt.Sprintf("timeout: 2s\nsites:\n  - name: test\n    url: %s\n", url)
}

func TestRunExitCodes(t *testing.T) {
	okServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer okServer.Close()

	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer failServer.Close()

	okConfig := writeConfig(t, configWithSite(okServer.URL))
	failConfig := writeConfig(t, configWithSite(failServer.URL))
	invalidConfig := writeConfig(t, "sites: []\n")
	missingURLConfig := writeConfig(t, "sites:\n  - name: no-url\n")
	badTimeoutConfig := writeConfig(t, "timeout: soon\nsites:\n  - name: test\n    url: https://example.com\n")
	missingConfig := filepath.Join(t.TempDir(), "missing.yaml")

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout bool
		wantStderr bool
	}{
		{name: "ok prints a table", args: []string{"check", okConfig}, wantCode: 0, wantStdout: true},
		{name: "ok with json before the file", args: []string{"check", "--json", okConfig}, wantCode: 0, wantStdout: true},
		{name: "ok with json after the file", args: []string{"check", okConfig, "--json"}, wantCode: 0, wantStdout: true},
		{name: "failed site exits 1", args: []string{"check", failConfig}, wantCode: 1, wantStdout: true},
		{name: "invalid config exits 2", args: []string{"check", invalidConfig}, wantCode: 2, wantStderr: true},
		{name: "config missing url exits 2", args: []string{"check", missingURLConfig}, wantCode: 2, wantStderr: true},
		{name: "config bad timeout exits 2", args: []string{"check", badTimeoutConfig}, wantCode: 2, wantStderr: true},
		{name: "missing config file exits 2", args: []string{"check", missingConfig}, wantCode: 2, wantStderr: true},
		{name: "no arguments", args: nil, wantCode: 2, wantStderr: true},
		{name: "unknown command", args: []string{"bogus"}, wantCode: 2, wantStderr: true},
		{name: "missing file argument", args: []string{"check"}, wantCode: 2, wantStderr: true},
		{name: "too many arguments", args: []string{"check", okConfig, "extra"}, wantCode: 2, wantStderr: true},
		{name: "help", args: []string{"help"}, wantCode: 0, wantStdout: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			got := run(tt.args, &stdout, &stderr)

			if got != tt.wantCode {
				t.Errorf("run() = %d, want %d (stdout %q, stderr %q)", got, tt.wantCode, stdout.String(), stderr.String())
			}
			if tt.wantStdout && stdout.Len() == 0 {
				t.Error("stdout is empty, want output")
			}
			if !tt.wantStdout && stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			if tt.wantStderr && stderr.Len() == 0 {
				t.Error("stderr is empty, want an error or usage message")
			}
			if !tt.wantStderr && stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunJSONOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	path := writeConfig(t, configWithSite(srv.URL))

	var stdout, stderr bytes.Buffer
	if got := run([]string{"check", path, "--json"}, &stdout, &stderr); got != 0 {
		t.Fatalf("run() = %d, want 0 (stderr %q)", got, stderr.String())
	}

	var results []map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &results); err != nil {
		t.Fatalf("stdout is not one JSON array: %v\n%s", err, stdout.String())
	}
	if len(results) != 1 {
		t.Fatalf("decoded %d results, want 1", len(results))
	}

	if results[0]["status"] != "ok" {
		t.Errorf("status = %v, want ok", results[0]["status"])
	}

	latency, ok := results[0]["latency_ms"].(float64)
	if !ok {
		t.Fatalf("latency_ms = %v, want a number", results[0]["latency_ms"])
	}
	// Status ok means the check measured at most 2s, so a value above 2000 is
	// a nanosecond count leaking through instead of milliseconds.
	if latency < 0 || latency > 2000 {
		t.Errorf("latency_ms = %v, want milliseconds in [0, 2000]", latency)
	}
}

func TestRunTelegramMissingEnv(t *testing.T) {
	path := writeConfig(t, "sites:\n  - name: unreachable\n    url: https://example.com\n")

	tests := []struct {
		name      string
		token     string
		chatID    string
		wantInErr []string
	}{
		{name: "both missing", wantInErr: []string{"PULS_TELEGRAM_TOKEN", "PULS_TELEGRAM_CHAT_ID"}},
		{name: "missing token", chatID: "123", wantInErr: []string{"PULS_TELEGRAM_TOKEN"}},
		{name: "missing chat id", token: "bot-token", wantInErr: []string{"PULS_TELEGRAM_CHAT_ID"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PULS_TELEGRAM_TOKEN", tt.token)
			t.Setenv("PULS_TELEGRAM_CHAT_ID", tt.chatID)

			var stdout, stderr bytes.Buffer
			if got := run([]string{"check", path, "--telegram"}, &stdout, &stderr); got != 2 {
				t.Fatalf("run() = %d, want 2 (stderr %q)", got, stderr.String())
			}

			for _, want := range tt.wantInErr {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr = %q, want it to name %s", stderr.String(), want)
				}
			}
			// The check must not run: the command refuses before printing a report.
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestRunTelegramSendsOneMessageForFailedSite(t *testing.T) {
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer failServer.Close()

	path := writeConfig(t, configWithSite(failServer.URL))

	tests := []struct {
		name string
		args []string
	}{
		{name: "telegram before the file", args: []string{"check", "--telegram", path}},
		{name: "telegram after the file", args: []string{"check", path, "--telegram"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			type message struct {
				ChatID string `json:"chat_id"`
				Text   string `json:"text"`
			}

			var (
				mu       sync.Mutex
				messages []message
				paths    []string
			)
			tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var got message
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Errorf("decode telegram body: %v", err)
				}

				mu.Lock()
				messages = append(messages, got)
				paths = append(paths, r.URL.Path)
				mu.Unlock()

				w.WriteHeader(http.StatusOK)
			}))
			defer tg.Close()

			oldBase := notify.BaseURL
			notify.BaseURL = tg.URL
			t.Cleanup(func() { notify.BaseURL = oldBase })

			t.Setenv("PULS_TELEGRAM_TOKEN", "test-token")
			t.Setenv("PULS_TELEGRAM_CHAT_ID", "42")

			var stdout, stderr bytes.Buffer
			if got := run(tt.args, &stdout, &stderr); got != 1 {
				t.Fatalf("run() = %d, want 1 (stderr %q)", got, stderr.String())
			}

			mu.Lock()
			gotMessages := append([]message(nil), messages...)
			gotPaths := append([]string(nil), paths...)
			mu.Unlock()

			if len(gotMessages) != 1 {
				t.Fatalf("telegram received %d messages, want exactly 1", len(gotMessages))
			}
			if gotPaths[0] != "/bottest-token/sendMessage" {
				t.Errorf("path = %q, want /bottest-token/sendMessage", gotPaths[0])
			}
			if gotMessages[0].ChatID != "42" {
				t.Errorf("chat_id = %q, want 42", gotMessages[0].ChatID)
			}
			if !strings.Contains(gotMessages[0].Text, "test") || !strings.Contains(gotMessages[0].Text, failServer.URL) {
				t.Errorf("text = %q, want it to contain the site name and URL", gotMessages[0].Text)
			}
			if strings.Contains(stdout.String()+stderr.String(), "test-token") {
				t.Error("output leaks the bot token")
			}
		})
	}
}

func TestRunTelegramWarningDoesNotChangeExitCode(t *testing.T) {
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer failServer.Close()

	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer tg.Close()

	oldBase := notify.BaseURL
	notify.BaseURL = tg.URL
	t.Cleanup(func() { notify.BaseURL = oldBase })

	t.Setenv("PULS_TELEGRAM_TOKEN", "test-token")
	t.Setenv("PULS_TELEGRAM_CHAT_ID", "42")

	path := writeConfig(t, configWithSite(failServer.URL))

	var stdout, stderr bytes.Buffer
	if got := run([]string{"check", path, "--telegram"}, &stdout, &stderr); got != 1 {
		t.Fatalf("run() = %d, want 1: a notify error must not change the exit code", got)
	}
	if !strings.Contains(stderr.String(), "telegram") {
		t.Errorf("stderr = %q, want a telegram warning", stderr.String())
	}
}

func TestRunTelegramNotCalledWhenAllHealthy(t *testing.T) {
	okServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer okServer.Close()

	var calls atomic.Int32
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer tg.Close()

	oldBase := notify.BaseURL
	notify.BaseURL = tg.URL
	t.Cleanup(func() { notify.BaseURL = oldBase })

	t.Setenv("PULS_TELEGRAM_TOKEN", "test-token")
	t.Setenv("PULS_TELEGRAM_CHAT_ID", "42")

	path := writeConfig(t, configWithSite(okServer.URL))

	var stdout, stderr bytes.Buffer
	if got := run([]string{"check", path, "--telegram"}, &stdout, &stderr); got != 0 {
		t.Fatalf("run() = %d, want 0 (stderr %q)", got, stderr.String())
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("telegram received %d requests, want 0", got)
	}
}
