package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/tracing"
)

func TestRetriesOnlyGETAndRedactsLogs(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 || r.Method == http.MethodPost {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}

		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()
	var logs strings.Builder
	client := New(slog.New(slog.NewTextHandler(&logs, nil)))
	client.Backoff = time.Millisecond
	req, _ := NewRequest(context.Background(), http.MethodGet, server.URL+"/?key=fake-secret", nil)
	body, err := client.Do(req, "fake-service")
	if err != nil || string(body) != "ok" || calls != 2 {
		t.Fatalf("GET retry failed: calls=%d err=%v", calls, err)
	}
	req, _ = NewRequest(context.Background(), http.MethodPost, server.URL+"/?key=fake-secret", nil)
	if _, err := client.Do(req, "fake-service"); err == nil || calls != 3 {
		t.Fatal("POST should fail without retry")
	}
	if strings.Contains(logs.String(), "fake-secret") || strings.Contains(logs.String(), server.URL) {
		t.Fatal("request URL or secret appeared in logs")
	}
}

func TestStructuredRequestLogOmitsUntrustedValues(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "private-title fake-secret")
	}))
	defer server.Close()
	var logs strings.Builder
	client := New(slog.New(slog.NewJSONHandler(&logs, nil)))
	req, err := NewRequest(context.Background(), http.MethodGet, server.URL+"/private-path?key=fake-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "fake-secret")
	if _, err := client.Do(req, "private-title"); err == nil {
		t.Fatal("expected an HTTP error")
	}
	for _, private := range []string{"private-title", "private-path", "fake-secret", server.URL} {
		if strings.Contains(logs.String(), private) {
			t.Fatalf("request log leaked %q", private)
		}
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(logs.String()), &entry); err != nil {
		t.Fatalf("request log is not JSON: %v", err)
	}
	if entry["msg"] != "service_request" || entry["service"] != "other" || entry["outcome"] != "http_error" || entry["http_status"] != float64(http.StatusUnauthorized) {
		t.Fatalf("unexpected request log: %v", entry)
	}
}

func TestResponseBodyTimeoutIsTyped(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	client := New(nil)
	client.Retries = 0
	client.HTTP.Timeout = 50 * time.Millisecond
	req, err := NewRequest(context.Background(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Do(req, "Sonarr")
	var timeout *TimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("body timeout was not typed: %v", err)
	}
}

type cancelObserver struct {
	cancel   context.CancelFunc
	attempts int
}

func (o *cancelObserver) ObserveAttempt(_ string, _ string, _ int) {
	o.attempts++
	o.cancel()
}

func (*cancelObserver) ObserveTimeout(string) {}

func TestCancellationDuringBackoff(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := New(nil)
	client.Backoff = time.Hour
	observer := &cancelObserver{cancel: cancel}
	client.Observer = observer
	req, _ := NewRequest(ctx, http.MethodGet, server.URL, nil)
	if _, err := client.Do(req, "fake"); err == nil {
		t.Fatal("canceled request succeeded")
	}
	if observer.attempts != 1 {
		t.Fatalf("expected one attempt before cancellation, got %d", observer.attempts)
	}
}

func TestResponseSizeAndStatusErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/denied" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "fake-secret")
			return
		}
		_, _ = io.WriteString(w, strings.Repeat("x", maxBody+1))
	}))
	defer server.Close()
	client := New(nil)
	req, _ := NewRequest(context.Background(), http.MethodGet, server.URL, nil)
	if _, err := client.Do(req, "fake"); err == nil {
		t.Fatal("default body limit was not enforced")
	}
	if body, err := client.DoLimit(req, "fake", maxBody+1); err != nil || len(body) != maxBody+1 {
		t.Fatalf("explicit body limit failed: %v", err)
	}
	req, _ = NewRequest(context.Background(), http.MethodGet, server.URL+"/denied?key=fake-secret", nil)
	_, err := client.Do(req, "fake")
	var status *StatusError
	if !errors.As(err, &status) || status.Code != http.StatusForbidden || strings.Contains(err.Error(), "fake-secret") {
		t.Fatalf("invalid or unredacted status error: %v", err)
	}
}

func TestDoStatusNeverFollowsRedirects(t *testing.T) {
	var redirected atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected.Add(1)
	}))
	defer destination.Close()
	var calls atomic.Int32
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	client := New(nil)
	client.HTTP = &http.Client{Timeout: time.Second}
	req, err := NewRequest(context.Background(), http.MethodPost, source.URL, strings.NewReader("private"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", "fake-key")
	status, _, err := client.DoStatus(req, "Sonarr", maxBody)
	var statusErr *StatusError
	if status != http.StatusTemporaryRedirect || !errors.As(err, &statusErr) ||
		calls.Load() != 1 || redirected.Load() != 0 {
		t.Fatalf("redirect was followed or not reported: status=%d calls=%d redirected=%d err=%v",
			status, calls.Load(), redirected.Load(), err)
	}
}

type failingTraceWriter struct{}

func (failingTraceWriter) Write([]byte) (int, error) { return 0, errors.New("private output failure") }

func TestDoStatusTraceFailureAfterResponseIsReported(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()
	recorder := tracing.New(failingTraceWriter{})
	defer func() { _ = recorder.Close(context.Background()) }()
	ctx := tracing.With(context.Background(), recorder)
	client := New(nil)
	for i := 0; i < 2; i++ {
		req, err := NewRequest(ctx, http.MethodPost, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		status, _, err := client.DoStatus(req, "Sonarr", maxBody)
		if status != 0 || err == nil || err.Error() != "trace output failed" {
			t.Fatalf("trace failure was not reported safely: status=%d err=%v", status, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("failed trace did not block the next request: calls=%d", calls.Load())
	}
}
