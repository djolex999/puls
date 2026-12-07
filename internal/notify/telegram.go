// Package notify sends alerts about failed checks to external services.
//
// It only knows how to talk to Telegram. internal/check decides what failed
// and cmd/puls decides when to call this package.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/djolex999/puls/internal/check"
)

// BaseURL is the root of the Telegram Bot API.
//
// WHY it is a variable: tests point it at an httptest server, so they never
// touch the real Telegram service.
var BaseURL = "https://api.telegram.org"

// WHY package variables: tests shrink the wait cap, the unit and the request
// timeout so retry and timeout tests finish in milliseconds. Production never
// changes them.
var (
	// maxRetryWait caps how long a 429 response can make Telegram wait.
	maxRetryWait = 30 * time.Second

	// retryUnit is the duration of one retry_after second.
	retryUnit = time.Second

	// requestTimeout bounds one HTTP attempt to Telegram. The shared client
	// has no Timeout, so without this a hung request blocks the CLI.
	requestTimeout = 10 * time.Second
)

// Telegram sends one plain-text message for every result whose status is fail.
//
// Healthy (ok) and slow sites are skipped. Messages are sent one at a time, a
// failed message does not stop the others, and all failures are returned
// together with errors.Join.
//
// The bot token is part of every request URL, but it never appears in a
// returned error; safeRequestError strips the URL and redacts the token.
func Telegram(ctx context.Context, client *http.Client, token, chatID string, results []check.Result) error {
	var errs []error

	for _, r := range results {
		if r.Status != check.StatusFail {
			continue
		}

		text := fmt.Sprintf("puls: %s is DOWN (%s) - %s", r.Name, r.URL, r.Err)
		if err := sendMessage(ctx, client, token, chatID, text); err != nil {
			// WHY the site name: with several failures the caller needs to
			// know which message failed.
			errs = append(errs, fmt.Errorf("%s: %w", r.Name, err))
		}
	}

	return errors.Join(errs...)
}

// sendMessage posts one message and retries once after a 429.
func sendMessage(ctx context.Context, client *http.Client, token, chatID, text string) error {
	payload, err := json.Marshal(map[string]string{
		"chat_id": chatID,
		"text":    text,
	})
	if err != nil {
		return fmt.Errorf("telegram: encode message: %v", err)
	}

	// WHY the token is in the path: that is the Telegram Bot API shape
	// (/bot<token>/sendMessage), not a choice of ours.
	endpoint := BaseURL + "/bot" + token + "/sendMessage"

	for attempt := 0; attempt < 2; attempt++ {
		// WHY a per-attempt context: the shared client has no Timeout, so
		// each request needs its own deadline. It is cancelled explicitly
		// after the attempt instead of deferred, so the 429 wait below does
		// not keep it open.
		attemptCtx, cancel := context.WithTimeout(ctx, requestTimeout)

		req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			cancel()
			return safeRequestError(err, token)
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			cancel()
			return safeRequestError(err, token)
		}

		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		cancel()
		if readErr != nil {
			return fmt.Errorf("telegram: read response: %v", readErr)
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			if attempt == 1 {
				return fmt.Errorf("telegram: still rate limited after retry (HTTP %d)", resp.StatusCode)
			}

			wait := retryAfter(body, resp.Header)
			if wait > maxRetryWait {
				wait = maxRetryWait
			}

			// WHY a timer and select: the wait must be interruptible, so a
			// cancelled run does not sleep out the backoff.
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("telegram: wait before retry: %w", ctx.Err())
			case <-timer.C:
			}
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			// WHY only the code: the body is not needed to act, and a short
			// error is one less place where sensitive text could end up.
			return fmt.Errorf("telegram: sendMessage returned HTTP %d", resp.StatusCode)
		}

		return nil
	}

	// The second attempt always returns above, so this is unreachable.
	return errors.New("telegram: retry loop ended unexpectedly")
}

// retryAfter returns how long to wait before retrying a 429.
//
// It reads the JSON parameters.retry_after that Telegram sends, then the
// Retry-After header, then falls back to one second. Seconds are scaled by
// retryUnit so tests can make the wait tiny.
func retryAfter(body []byte, header http.Header) time.Duration {
	var response struct {
		Parameters struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(body, &response); err == nil && response.Parameters.RetryAfter > 0 {
		return time.Duration(response.Parameters.RetryAfter) * retryUnit
	}

	if value := header.Get("Retry-After"); value != "" {
		if seconds, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && seconds > 0 {
			return time.Duration(seconds) * retryUnit
		}
	}

	return retryUnit
}

// safeRequestError turns a request error into one that cannot leak the token.
//
// WHY: net/http wraps request failures in *url.Error, and that type includes
// the full URL, whose path carries the bot token. Using only the inner error
// drops the URL. The token is redacted as well, in case a transport echoed it
// somewhere else.
func safeRequestError(err error, token string) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}

	message := err.Error()
	if token != "" {
		message = strings.ReplaceAll(message, token, "[redacted]")
	}

	return fmt.Errorf("telegram: request failed: %s", message)
}
