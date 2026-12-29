package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type HistoryStore interface {
	SaveExchange(ctx context.Context, conversation, question, answer, tools string, now time.Time) error
	PurgeHistory(ctx context.Context, now time.Time, days int) error
}

// Recorder saves redacted questions, answers, and tool summaries for a retention period.
type Recorder struct {
	Session
	store  HistoryStore
	redact func(string) string
	days   int
	log    io.Writer

	mu           sync.Mutex
	conversation string
}

// NewRecorder purges expired history and returns session unchanged when days is zero.
func NewRecorder(ctx context.Context, session Session, store HistoryStore, redact func(string) string, days int, log io.Writer) (Session, error) {
	if err := store.PurgeHistory(ctx, time.Now(), days); err != nil {
		return nil, err
	}
	if days == 0 {
		return session, nil
	}
	id, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("could not start conversation: %w", err)
	}
	return &Recorder{Session: session, store: store, redact: redact, days: days, log: log, conversation: id}, nil
}

func (r *Recorder) AskWithTrace(ctx context.Context, role tools.Role, text string) (string, []agent.ToolTrace, error) {
	r.mu.Lock()
	conversation := r.conversation
	r.mu.Unlock()
	answer, traces, err := r.Session.AskWithTrace(ctx, role, text)
	saved := answer
	if err != nil {
		saved = "Error: " + err.Error()
	}
	encoded, encodeErr := json.Marshal(traces)
	if encodeErr != nil {
		return answer, traces, fmt.Errorf("could not encode chat history")
	}
	// A client disconnecting should not lose the exchange.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	now := time.Now()
	saveErr := r.store.SaveExchange(saveCtx, conversation, r.redact(text), r.redact(saved), string(encoded), now)
	if saveErr == nil {
		saveErr = r.store.PurgeHistory(saveCtx, now, r.days)
	}
	if saveErr != nil {
		if r.log != nil {
			_, _ = fmt.Fprintln(r.log, "Warning: could not persist chat history.")
		}
		return answer, traces, fmt.Errorf("could not persist chat history; the model request may have completed")
	}
	return answer, traces, err
}

func (r *Recorder) Reset(ctx context.Context) error {
	if err := r.Session.Reset(ctx); err != nil {
		return err
	}
	id, err := randomToken()
	if err != nil {
		return fmt.Errorf("could not start conversation: %w", err)
	}
	r.mu.Lock()
	r.conversation = id
	r.mu.Unlock()
	return nil
}
