// Package obs provides correlation IDs and a shared vocabulary for operation outcomes.
package obs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"

	"github.com/tmeazell1/marmalade/internal/httpclient"
)

// Kind names a correlation ID scope. IDs are random and carry no user, media,
// or service information. They belong in logs and traces, never metric labels.
type Kind string

const (
	Run   Kind = "run"   // one watch cycle, audit, or command
	Turn  Kind = "turn"  // one user message handled by the agent
	Model Kind = "model" // one model request
	Tool  Kind = "tool"  // one tool call
)

type ctxKey Kind

// NewID returns a random 16-character identifier.
func NewID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand does not fail on supported platforms; never block work on an ID.
		return "0000000000000000"
	}
	return hex.EncodeToString(b)
}

// With returns a context carrying id for kind.
func With(ctx context.Context, kind Kind, id string) context.Context {
	return context.WithValue(ctx, ctxKey(kind), id)
}

// ID returns the identifier for kind, or an empty string.
func ID(ctx context.Context, kind Kind) string {
	id, _ := ctx.Value(ctxKey(kind)).(string)
	return id
}

// Ensure returns ctx with a new ID for kind unless it already has one.
func Ensure(ctx context.Context, kind Kind) (context.Context, string) {
	if id := ID(ctx, kind); id != "" {
		return ctx, id
	}
	id := NewID()
	return With(ctx, kind, id), id
}

// Status describes how completely an operation observed the system.
// "No findings" is only meaningful for a Complete operation.
type Status string

const (
	// Complete means every check finished and its data was fully read.
	Complete Status = "complete"
	// Partial means some checks finished and others did not, or data was truncated.
	Partial Status = "partial"
	// Unsupported means the service does not provide the data (for example, an
	// endpoint missing in that version). It is not proof of absence.
	Unsupported Status = "unsupported"
	// Timeout means the operation ran out of time.
	Timeout Status = "timeout"
	// Failed means the operation could not be completed.
	Failed Status = "failed"
)

// Classify maps an error to an outcome status without inspecting message text.
func Classify(err error) Status {
	if err == nil {
		return Complete
	}
	var timeout *httpclient.TimeoutError
	var status *httpclient.StatusError
	var netErr net.Error
	switch {
	case errors.As(err, &timeout), errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return Timeout
	case errors.As(err, &status) && (status.Code == 404 || status.Code == 405 || status.Code == 501):
		return Unsupported
	}
	return Failed
}

// Worst returns the most serious status, ordered Failed, Timeout, Unsupported, Partial, Complete.
func Worst(statuses ...Status) Status {
	rank := map[Status]int{Complete: 0, Partial: 1, Unsupported: 2, Timeout: 3, Failed: 4}
	worst := Complete
	for _, s := range statuses {
		if rank[s] > rank[worst] {
			worst = s
		}
	}
	return worst
}
