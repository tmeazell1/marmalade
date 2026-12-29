package eval

import (
	"context"
	"sync"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent/openai"
)

// CountingBudget records provider-reported usage while delegating admission
// control to a real budget. It never weakens the wrapped budget's checks.
type CountingBudget struct {
	Inner openai.Budget

	mu                     sync.Mutex
	requests               int
	inputTokens, outTokens int64
}

// ModelOutcomes counts provider-request failures without storing provider data.
type ModelOutcomes struct {
	mu       sync.Mutex
	failures int
}

func (m *ModelOutcomes) ObserveModel(outcome string, _ time.Duration, _, _ int, _ bool) {
	switch outcome {
	case "request_failed", "http_error", "invalid_response":
		m.mu.Lock()
		m.failures++
		m.mu.Unlock()
	}
}

func (m *ModelOutcomes) ProviderFailures() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.failures
}

func (b *CountingBudget) Reserve(ctx context.Context, model string, requestBytes, maxOutputTokens int) (openai.Reservation, error) {
	reservation, err := b.Inner.Reserve(ctx, model, requestBytes, maxOutputTokens)
	if err != nil {
		return nil, err
	}
	return &countingReservation{inner: reservation, parent: b}, nil
}

// Totals returns requests with valid provider usage, including unsettled requests.
func (b *CountingBudget) Totals() (requests int, input, output int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.requests, b.inputTokens, b.outTokens
}

type countingReservation struct {
	inner  openai.Reservation
	parent *CountingBudget
	once   sync.Once
}

func (r *countingReservation) Settle(ctx context.Context, usage openai.Usage) error {
	if usage.InputTokens > 0 && usage.OutputTokens >= 0 {
		r.once.Do(func() {
			r.parent.mu.Lock()
			defer r.parent.mu.Unlock()
			r.parent.requests++
			r.parent.inputTokens += int64(usage.InputTokens)
			r.parent.outTokens += int64(usage.OutputTokens)
		})
	}
	return r.inner.Settle(ctx, usage)
}
