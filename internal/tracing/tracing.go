// Package tracing records opt-in, local, privacy-bounded OpenTelemetry spans.
package tracing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

type Kind string

const (
	Command Kind = "command"
	Run     Kind = "watch.run"
	Turn    Kind = "agent.turn"
	Model   Kind = "model.request"
	Tool    Kind = "tool.call"
	Service Kind = "service.request"
)

type contextKey struct{}

type Recorder struct {
	mu       sync.Mutex
	writer   io.Writer
	failed   bool
	provider *sdktrace.TracerProvider
}

// New enables synchronous local JSON span output for contexts using Recorder.
func New(writer io.Writer) *Recorder {
	r := &Recorder{writer: writer}
	if writer == nil {
		r.writer, r.failed = io.Discard, true
	}
	r.provider = sdktrace.NewTracerProvider(sdktrace.WithResource(resource.Empty()), sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSpanProcessor(r))
	return r
}

func With(ctx context.Context, recorder *Recorder) context.Context {
	return context.WithValue(ctx, contextKey{}, recorder)
}

func From(ctx context.Context) *Recorder {
	recorder, _ := ctx.Value(contextKey{}).(*Recorder)
	return recorder
}

func Error(ctx context.Context) error {
	if recorder := From(ctx); recorder != nil {
		return recorder.Err()
	}
	return nil
}

func (r *Recorder) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed {
		return errors.New("trace output failed")
	}
	return nil
}

func (r *Recorder) Close(ctx context.Context) error {
	if err := r.provider.Shutdown(ctx); err != nil {
		return errors.New("trace shutdown failed")
	}
	return r.Err()
}

// Start creates a child span. Without an explicit recorder, tracing is a no-op.
func Start(ctx context.Context, kind Kind) (context.Context, trace.Span) {
	kind = safeKind(kind)
	if recorder := From(ctx); recorder != nil {
		return recorder.provider.Tracer("marmalade").Start(ctx, string(kind))
	}
	return noop.NewTracerProvider().Tracer("marmalade").Start(ctx, string(kind))
}

func safeKind(kind Kind) Kind {
	switch kind {
	case Command, Run, Turn, Model, Tool, Service:
		return kind
	default:
		return "other"
	}
}

func Set(span trace.Span, key, value string) {
	if safe, ok := safeAttribute(key, value); ok {
		span.SetAttributes(attribute.String(key, safe))
	}
}

func Finish(span trace.Span, outcome string) {
	Set(span, "outcome", outcome)
	if outcome != "success" && outcome != "complete" && outcome != "completed" {
		span.SetStatus(codes.Error, "")
	}
	span.End()
}

// OnStart intentionally adds no request or resource data.
func (*Recorder) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

func (r *Recorder) OnEnd(span sdktrace.ReadOnlySpan) {
	attrs := make(map[string]string)
	for _, attr := range span.Attributes() {
		if attr.Value.Type() != attribute.STRING {
			continue
		}
		if value, ok := safeAttribute(string(attr.Key), attr.Value.AsString()); ok {
			attrs[string(attr.Key)] = value
		}
	}
	entry := struct {
		Event    string            `json:"event"`
		TraceID  string            `json:"trace_id"`
		SpanID   string            `json:"span_id"`
		ParentID string            `json:"parent_span_id,omitempty"`
		Name     string            `json:"name"`
		Started  time.Time         `json:"started_at"`
		Duration int64             `json:"duration_ms"`
		Attrs    map[string]string `json:"attributes,omitempty"`
	}{
		Event: "span", TraceID: span.SpanContext().TraceID().String(), SpanID: span.SpanContext().SpanID().String(),
		Name: string(safeKind(Kind(span.Name()))), Started: span.StartTime().UTC(), Duration: span.EndTime().Sub(span.StartTime()).Milliseconds(), Attrs: attrs,
	}
	if span.Parent().IsValid() {
		entry.ParentID = span.Parent().SpanID().String()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.failed {
		data, err := json.Marshal(entry)
		if err != nil {
			r.failed = true
			return
		}
		data = append(data, '\n')
		if n, err := r.writer.Write(data); err != nil || n != len(data) {
			r.failed = true
		}
	}
}

func (r *Recorder) Shutdown(context.Context) error   { return r.Err() }
func (r *Recorder) ForceFlush(context.Context) error { return r.Err() }

func safeAttribute(key, value string) (string, bool) {
	switch key {
	case "command_id", "run_id", "turn_id", "tool_id", "model_request_id":
		if len(value) == 16 && strings.Trim(value, "0123456789abcdef") == "" {
			return value, true
		}
		return "", false
	case "command":
		switch value {
		case "check", "audit", "watch", "chat", "serve", "budget", "eval":
			return value, true
		}
	case "service":
		switch value {
		case "Sonarr", "Radarr", "Prowlarr", "Jellyfin", "SABnzbd", "qBittorrent", "ntfy":
			return value, true
		}
	case "tool":
		switch value {
		case "get_service_health", "get_download_queue", "get_failed_downloads", "get_missing_media",
			"get_disk_status", "compare_library_item", "get_indexer_status", "get_series_episodes",
			"get_jellyfin_episodes", "search_titles", "get_season_episodes":
			return value, true
		}
	case "outcome":
		switch value {
		case "success", "complete", "completed", "partial", "unsupported", "timeout", "failed",
			"invalid_request", "budget_denied", "request_failed", "http_error", "invalid_response", "settlement_failed":
			return value, true
		}
	default:
		return "", false
	}
	return "other", true
}
