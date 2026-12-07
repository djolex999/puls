package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djolex999/puls/internal/check"
)

// setBaseURL points the package at baseURL for one test and restores the real
// Telegram API afterwards.
func setBaseURL(t *testing.T, baseURL string) {
	t.Helper()

	old := BaseURL
	BaseURL = baseURL
	t.Cleanup(func() { BaseURL = old })
}

// fastRetry shrinks the 429 wait and its unit so retry tests finish fast.
func fastRetry(t *testing.T) {
	t.Helper()

	oldCap, oldUnit := maxRetryWait, retryUnit
	maxRetryWait = 50 * time.Millisecond
	retryUnit = time.Millisecond
	t.Cleanup(func() {
		maxRetryWait = oldCap
		retryUnit = oldUnit
	})
}

// sentMessage is one request the fake Telegram server received.
type sentMessage struct {
	Path   string
	ChatID string
	Text   string
}

// messageRecorder collects requests across the server's handler goroutine.
type messageRecorder struct {
	mu       sync.Mutex
	messages []sentMessage
}

func (r *messageRecorder) add(m sentMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, m)
}

func (r *messageRecorder) all() []sentMessage {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]sentMessage, len(r.messages))
	copy(out, r.messages)
	return out
}

func TestTelegramSendsOneMessagePerFailedSite(t *testing.T) {
	rec := &messageRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}

		var payload struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode body: %v", err)
		}

		rec.add(sentMessage{Path: r.URL.Path, ChatID: payload.ChatID, Text: payload.Text})
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	setBaseURL(t, srv.URL)

	results := []check.Result{
		{Name: "healthy", URL: "https://healthy.example", Status: check.StatusOK},
		{Name: "slow", URL: "https://slow.example", Status: check.StatusSlow},
		{Name: "down-one", URL: "https://one.example", Status: check.StatusFail, Err: "got HTTP 500, want 200"},
		{Name: "down-two", URL: "https://two.example", Status: check.StatusFail, Err: "context deadline exceeded"},
	}

	if err := Telegram(context.Background(), http.DefaultClient, "secret-token", "42", results); err != nil {
		t.Fatalf("Telegram() error = %v, want nil", err)
	}

	messages := rec.all()
	if len(messages) != 2 {
		t.Fatalf("sent %d messages, want 2: %+v", len(messages), messages)
	}

	wants := []struct{ name, url string }{
		{"down-one", "https://one.example"},
		{"down-two", "https://two.example"},
	}
	for i, want := range wants {
		got := messages[i]
		if got.Path != "/botsecret-token/sendMessage" {
			t.Errorf("path = %q, want /botsecret-token/sendMessage", got.Path)
		}
		if got.ChatID != "42" {
			t.Errorf("chat_id = %q, want 42", got.ChatID)
		}
		if !strings.Contains(got.Text, want.name) || !strings.Contains(got.Text, want.url) {
			t.Errorf("text = %q, want it to contain %q and %q", got.Text, want.name, want.url)
		}
	}
}

func TestTelegramSendsNothingWhenAllHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request to %s", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	setBaseURL(t, srv.URL)

	results := []check.Result{
		{Name: "ok", URL: "https://ok.example", Status: check.StatusOK},
		{Name: "slow", URL: "https://slow.example", Status: check.StatusSlow},
	}

	if err := Telegram(context.Background(), http.DefaultClient, "secret-token", "42", results); err != nil {
		t.Fatalf("Telegram() error = %v, want nil", err)
	}
}

func TestTelegramRetriesOnceAfter429(t *testing.T) {
	fastRetry(t)

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"ok":false,"error_code":429,"parameters":{"retry_after":1}}`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	setBaseURL(t, srv.URL)

	err := Telegram(context.Background(), http.DefaultClient, "secret-token", "42", []check.Result{
		{Name: "down", URL: "https://down.example", Status: check.StatusFail, Err: "boom"},
	})
	if err != nil {
		t.Fatalf("Telegram() error = %v, want nil", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("requests = %d, want 2 (one initial, one retry)", got)
	}
}

func TestTelegramFailsAfterSecond429(t *testing.T) {
	fastRetry(t)

	const token = "secret-token"
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"parameters":{"retry_after":1}}`)
	}))
	defer srv.Close()
	setBaseURL(t, srv.URL)

	err := Telegram(context.Background(), http.DefaultClient, token, "42", []check.Result{
		{Name: "down", URL: "https://down.example", Status: check.StatusFail, Err: "boom"},
	})
	if err == nil {
		t.Fatal("Telegram() error = nil, want a rate-limit error")
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("error %q leaks the bot token", err)
	}
}

func TestTelegramReturnsHTTPStatusWithoutToken(t *testing.T) {
	const token = "secret-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	setBaseURL(t, srv.URL)

	err := Telegram(context.Background(), http.DefaultClient, token, "42", []check.Result{
		{Name: "down", URL: "https://down.example", Status: check.StatusFail, Err: "boom"},
	})
	if err == nil {
		t.Fatal("Telegram() error = nil, want an HTTP 500 error")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error = %q, want it to mention HTTP 500", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("error %q leaks the bot token", err)
	}
}

func TestTelegramTransportErrorHidesToken(t *testing.T) {
	const token = "secret-token"
	const chatID = "chat-id-42"

	// A closed httptest server gives a connection refused *url.Error whose
	// URL contains the token, which is exactly what must not leak.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	baseURL := srv.URL
	srv.Close()
	setBaseURL(t, baseURL)

	err := Telegram(context.Background(), http.DefaultClient, token, chatID, []check.Result{
		{Name: "down", URL: "https://down.example", Status: check.StatusFail, Err: "boom"},
	})
	if err == nil {
		t.Fatal("Telegram() error = nil, want a transport error")
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("error %q leaks the bot token", err)
	}
	if strings.Contains(err.Error(), chatID) {
		t.Errorf("error %q leaks the chat id", err)
	}
}

func TestTelegramRequestTimesOut(t *testing.T) {
	const token = "secret-token"

	old := requestTimeout
	requestTimeout = 50 * time.Millisecond
	t.Cleanup(func() { requestTimeout = old })

	// The handler blocks until released or until the client gives up, so the
	// request cannot succeed. Cleanups run LIFO: close(release) first, then
	// srv.Close, so httptest does not wait on a blocked handler.
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	setBaseURL(t, srv.URL)

	start := time.Now()
	err := Telegram(context.Background(), http.DefaultClient, token, "42", []check.Result{
		{Name: "down", URL: "https://down.example", Status: check.StatusFail, Err: "boom"},
	})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Telegram() error = nil, want a timeout error")
	}
	if elapsed >= time.Second {
		t.Errorf("Telegram() took %v, want well under 1s", elapsed)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("error %q leaks the bot token", err)
	}
}

func TestTelegramKeepsGoingAfterOneMessageFails(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	setBaseURL(t, srv.URL)

	err := Telegram(context.Background(), http.DefaultClient, "secret-token", "42", []check.Result{
		{Name: "down-one", URL: "https://one.example", Status: check.StatusFail, Err: "boom"},
		{Name: "down-two", URL: "https://two.example", Status: check.StatusFail, Err: "boom"},
	})
	if err == nil {
		t.Fatal("Telegram() error = nil, want both failures joined")
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("requests = %d, want 2: one message per failure", got)
	}
	if !strings.Contains(err.Error(), "down-one") || !strings.Contains(err.Error(), "down-two") {
		t.Errorf("error = %q, want it to name both failed sites", err)
	}
}

func TestRetryAfter(t *testing.T) {
	oldUnit := retryUnit
	retryUnit = time.Second
	t.Cleanup(func() { retryUnit = oldUnit })

	tests := []struct {
		name   string
		body   string
		header string
		want   time.Duration
	}{
		{name: "json retry_after", body: `{"parameters":{"retry_after":7}}`, want: 7 * time.Second},
		{name: "header fallback", header: "3", want: 3 * time.Second},
		{name: "default when both are absent", body: `{"parameters":{}}`, want: time.Second},
		{name: "invalid header falls back to default", header: "soon", want: time.Second},
		{name: "zero body falls back to header", body: `{"parameters":{"retry_after":0}}`, header: "2", want: 2 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			header := http.Header{}
			if tt.header != "" {
				header.Set("Retry-After", tt.header)
			}

			if got := retryAfter([]byte(tt.body), header); got != tt.want {
				t.Errorf("retryAfter() = %v, want %v", got, tt.want)
			}
		})
	}
}
