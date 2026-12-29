package tracing

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("private error") }

type shortWriter struct{}

func (shortWriter) Write(data []byte) (int, error) { return len(data) - 1, nil }

func TestSpanExportAllowlistAndFailure(t *testing.T) {
	t.Setenv("OTEL_TRACES_SAMPLER", "always_off")
	var out strings.Builder
	recorder := New(&out)
	ctx := With(context.Background(), recorder)
	_, span := Start(ctx, Kind("private title"))
	span.SetName("private path")
	span.SetAttributes(attribute.String("service", "secret token"), attribute.String("url", "private url"))
	span.SetAttributes(attribute.String("turn_id", "private-prompt"), attribute.String("tool_id", "0123456789abcdef"))
	Finish(span, "private outcome")
	if err := recorder.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private title", "private path", "secret token", "private url", "private outcome"} {
		if strings.Contains(out.String(), private) {
			t.Fatalf("trace leaked %q", private)
		}
	}
	if !strings.Contains(out.String(), `"name":"other"`) || !strings.Contains(out.String(), `"service":"other"`) {
		t.Fatalf("unsafe values were not bounded: %s", out.String())
	}
	if strings.Contains(out.String(), "private-prompt") || !strings.Contains(out.String(), `"tool_id":"0123456789abcdef"`) {
		t.Fatal("correlation IDs were not validated")
	}

	failed := New(failingWriter{})
	failedCtx := With(context.Background(), failed)
	_, span = Start(failedCtx, Turn)
	Finish(span, "success")
	if err := Error(failedCtx); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("output failure not safely surfaced: %v", err)
	}
	if err := failed.Close(context.Background()); err == nil {
		t.Fatal("shutdown hid output failure")
	}
	short := New(shortWriter{})
	shortCtx := With(context.Background(), short)
	_, span = Start(shortCtx, Turn)
	Finish(span, "success")
	if err := Error(shortCtx); err == nil {
		t.Fatal("short trace write reported success")
	}
	_ = short.Close(context.Background())
}
