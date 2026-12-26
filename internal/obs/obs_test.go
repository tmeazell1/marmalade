package obs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/httpclient"
)

func TestIDsAreScopedAndInherited(t *testing.T) {
	ctx, run, err := Ensure(context.Background(), Run)
	if err != nil {
		t.Fatal(err)
	}
	again, same, err := Ensure(ctx, Run)
	if err != nil {
		t.Fatal(err)
	}
	if run == "" || len(run) != 16 || same != run || ID(again, Run) != run || ID(ctx, Turn) != "" {
		t.Fatalf("run IDs: %q %q", run, same)
	}
	first, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("IDs repeat")
	}
}

func TestIDGenerationFailsExplicitly(t *testing.T) {
	id, err := newID(failingReader{})
	if err == nil || id != "" {
		t.Fatalf("random failure returned ID %q and error %v", id, err)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("random source unavailable") }

func TestClassifyUsesErrorTypes(t *testing.T) {
	wrapped := fmt.Errorf("check failed: %w", &httpclient.StatusError{Code: 501})
	cases := []struct {
		err  error
		want Status
	}{
		{nil, Complete},
		{context.DeadlineExceeded, Timeout},
		{&httpclient.TimeoutError{}, Timeout},
		{wrapped, Unsupported},
		{&httpclient.StatusError{Code: 401}, Failed},
		{&httpclient.StatusError{Code: 503}, Failed},
		{errors.New("request failed or timed out"), Failed},
	}
	for _, tc := range cases {
		if got := Classify(tc.err); got != tc.want {
			t.Errorf("Classify(%v) = %s, want %s", tc.err, got, tc.want)
		}
	}
	if Worst(Complete, Partial, Timeout) != Timeout || Worst() != Complete || Worst(Unsupported, Failed) != Failed {
		t.Fatal("Worst ordering is wrong")
	}
}

func TestHTTPClientTimeoutsAreTyped(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(300 * time.Millisecond) }))
	defer server.Close()
	client := httpclient.New(nil)
	client.Retries = 0
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	req, err := httpclient.NewRequest(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Do(req, "fake")
	if Classify(err) != Timeout {
		t.Fatalf("timeout classified as %s: %v", Classify(err), err)
	}
	if got := err.Error(); got != "request failed or timed out" {
		t.Fatalf("timeout message changed: %q", got)
	}
}
