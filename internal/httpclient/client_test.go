package httpclient

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

func TestCancellationDuringBackoff(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := New(nil)
	req, _ := NewRequest(ctx, http.MethodGet, server.URL, nil)
	if _, err := client.Do(req, "fake"); err == nil {
		t.Fatal("canceled request succeeded")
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
