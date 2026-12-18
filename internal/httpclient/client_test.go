package httpclient

import (
	"context"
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
