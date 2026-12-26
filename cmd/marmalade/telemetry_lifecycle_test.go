package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/tracing"
)

type failedListener struct{}

func (failedListener) Accept() (net.Conn, error) { return nil, errors.New("listener failed") }
func (failedListener) Close() error              { return nil }
func (failedListener) Addr() net.Addr            { return &net.TCPAddr{} }

func TestHealthListenerFailureStopsWatcher(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failures := make(chan error, 1)
	go serveHealth(&http.Server{}, failedListener{}, cancel, failures)
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("listener failure did not stop watcher")
	}

	select {
	case err := <-failures:
		if err == nil {
			t.Fatal("listener failure was not reported")
		}
	default:
		t.Fatal("listener failure was not delivered")
	}
}

func TestWebRequestInheritsCommandTrace(t *testing.T) {
	recorder := tracing.New(io.Discard)
	ctx, command := tracing.Start(tracing.With(context.Background(), recorder), tracing.Command)
	traceID := command.SpanContext().TraceID()
	result := make(chan bool, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, turn := tracing.Start(req.Context(), tracing.Turn)
		result <- tracing.From(req.Context()) == recorder && turn.SpanContext().TraceID() == traceID
		tracing.Finish(turn, "completed")
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewUnstartedServer(handler)
	server.Config = newChatHTTPServer(ctx, handler)
	server.Start()
	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()
	if !<-result {
		t.Error("web request did not inherit the command trace")
	}
	server.Close()
	tracing.Finish(command, "success")
	if err := recorder.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestChatShutdownWaitsForCanceledRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handler := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		close(started)
		<-req.Context().Done()
		close(canceled)
		<-release
	})
	server := httptest.NewUnstartedServer(handler)
	server.Config = newChatHTTPServer(ctx, handler)
	server.Start()
	defer server.Close()
	requestDone := make(chan struct{})
	go func() {
		resp, err := server.Client().Get(server.URL)
		if err == nil {
			_ = resp.Body.Close()
		}
		close(requestDone)
	}()
	<-started
	stopped := make(chan error, 1)
	go func() { stopped <- stopChatOnCancel(ctx, server.Config) }()
	cancel()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("request did not receive cancellation")
	}
	select {
	case err := <-stopped:
		close(release)
		t.Fatalf("shutdown returned before request completed: %v", err)
	default:
	}
	close(release)
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not finish")
	}
	<-requestDone
}
