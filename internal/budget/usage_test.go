package budget

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent/openai"
	"github.com/tmeazell1/marmalade/internal/obs"
)

func TestPhase1LedgerUpgradesAndKeepsSettlementSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.sqlite")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE reservations (id INTEGER PRIMARY KEY, month TEXT NOT NULL, model TEXT NOT NULL, amount_nano INTEGER NOT NULL CHECK(amount_nano >= 0),
			output_limit INTEGER NOT NULL, state TEXT NOT NULL CHECK(state IN ('reserved','settled')), created_at TEXT NOT NULL, input_tokens INTEGER, output_tokens INTEGER)`,
		// Provider-reported, operator-verified (no tokens), and still pending.
		`INSERT INTO reservations VALUES (1, '2026-12', 'gpt-6-luna', 2000, 100, 'settled', '2026-12-01T00:00:00Z', 100, 10)`,
		`INSERT INTO reservations VALUES (2, '2026-12', 'gpt-6-luna', 5000, 100, 'settled', '2026-12-02T00:00:00Z', NULL, NULL)`,
		`INSERT INTO reservations VALUES (3, '2026-12', 'gpt-6-luna', 470000000, 100, 'reserved', '2026-12-03T00:00:00Z', NULL, NULL)`,
	} {
		if _, err := old.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	ledger, err := Open(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	month, usage, err := ledger.Usage(context.Background(), "2026-12")
	if err != nil || month != "2026-12" || len(usage) != 1 {
		t.Fatalf("usage = %+v, %v", usage, err)
	}
	got := usage[0]
	if got.Requests != 2 || got.ProviderReported != 1 || got.OperatorVerified != 1 || got.InputTokens != 100 || got.OutputTokens != 10 || got.EstimatedUSD != 0.000007 {
		t.Fatalf("upgrade changed settled accounting: %+v", got)
	}
	status, err := ledger.Status(context.Background())
	if err != nil || status.Unsettled != 1 {
		t.Fatalf("pending reservation lost in upgrade: %+v %v", status, err)
	}
	pending, err := ledger.Pending(context.Background())
	if err != nil || len(pending) != 1 || pending[0].RequestID != "" {
		t.Fatalf("legacy pending reservation should not invent an ID: %+v %v", pending, err)
	}
}

func TestRequestIDTracksReservationThroughSettlement(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "budget.sqlite"), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	ctx := obs.With(context.Background(), obs.Model, "0123456789abcdef")
	reservation, err := ledger.Reserve(ctx, modelName, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := ledger.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].RequestID != "0123456789abcdef" {
		t.Fatalf("correlation missing from reservation: %+v, %v", pending, err)
	}
	if _, err := ledger.Reserve(ctx, modelName, 10, 100); err == nil {
		t.Fatal("duplicate request ID accepted")
	}
	invalid := obs.With(context.Background(), obs.Model, "private-title")
	if _, err := ledger.Reserve(invalid, modelName, 10, 100); err == nil {
		t.Fatal("invalid correlation ID accepted")
	}
	if err := reservation.Settle(ctx, openai.Usage{InputTokens: 10, OutputTokens: 1}); err != nil {
		t.Fatal(err)
	}
	var requestID string
	if err := ledger.db.QueryRow(`SELECT request_id FROM reservations WHERE state='settled'`).Scan(&requestID); err != nil || requestID != "0123456789abcdef" {
		t.Fatalf("correlation missing after settlement: %q, %v", requestID, err)
	}
}

func TestUsageReportSeparatesSourcesAndMonths(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "budget.sqlite"), 5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ledger.now = func() time.Time { return now }
	ctx := context.Background()
	settle := func(in, out int) error {
		r, err := ledger.Reserve(ctx, modelName, 10, 100)
		if err != nil {
			t.Fatal(err)
		}
		return r.Settle(ctx, openai.Usage{InputTokens: in, OutputTokens: out})
	}
	if err := settle(1000, 50); err != nil {
		t.Fatal(err)
	}
	if err := settle(2000, 70); err != nil {
		t.Fatal(err)
	}
	// A request whose outcome is unknown stays reserved until an operator verifies it.
	unknown, err := ledger.Reserve(ctx, modelName, 10, 100)
	if err != nil || unknown == nil {
		t.Fatal(err)
	}
	// Output above the reserved limit is flagged and counted; it also blocks further requests.
	if err := settle(10, 101); err == nil {
		t.Fatal("over-limit usage was not reported")
	}
	if _, err := ledger.Reserve(ctx, modelName, 10, 100); err == nil {
		t.Fatal("over-limit usage did not block further requests")
	}
	now = now.Add(10 * time.Minute)
	pending, err := ledger.Pending(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v %v", pending, err)
	}
	if err := ledger.Reconcile(ctx, pending[0].ID, 0.01); err != nil {
		t.Fatal(err)
	}

	month, usage, err := ledger.Usage(ctx, "")
	if err != nil || month != "2026-12" || len(usage) != 1 {
		t.Fatalf("usage = %+v, %v", usage, err)
	}
	u := usage[0]
	if u.Requests != 4 || u.ProviderReported != 3 || u.OperatorVerified != 1 || u.OverReservation != 1 ||
		u.InputTokens != 3010 || u.OutputTokens != 221 {
		t.Fatalf("unexpected report: %+v", u)
	}
	if _, empty, err := ledger.Usage(ctx, "2026-11"); err != nil || len(empty) != 0 {
		t.Fatalf("another month leaked: %+v %v", empty, err)
	}
	for _, bad := range []string{"2026-13", "26-12", "2026-1", "2026-12'; DROP TABLE reservations;--"} {
		if _, _, err := ledger.Usage(ctx, bad); err == nil {
			t.Errorf("accepted month %q", bad)
		}
	}
}

func TestLedgerFailsClosedWhenDatabaseIsUnavailable(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "budget.sqlite"), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	reservation, err := ledger.Reserve(ctx, modelName, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Reserve(ctx, modelName, 10, 100); err == nil {
		t.Fatal("reservation succeeded without a database")
	}
	if err := reservation.Settle(ctx, openai.Usage{InputTokens: 10, OutputTokens: 1}); err == nil || !strings.Contains(err.Error(), "retained") {
		t.Fatalf("settlement did not report a retained reservation: %v", err)
	}
	if _, err := ledger.Status(ctx); err == nil {
		t.Fatal("status succeeded without a database")
	}
}

func TestCancelledContextCannotReserveOrSettle(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "budget.sqlite"), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	reservation, err := ledger.Reserve(context.Background(), modelName, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ledger.Reserve(cancelled, modelName, 10, 100); err == nil {
		t.Fatal("cancelled context reserved funds")
	}
	if err := reservation.Settle(cancelled, openai.Usage{InputTokens: 10, OutputTokens: 1}); err == nil {
		t.Fatal("cancelled context settled")
	}
	// The unsettled reservation stays charged until reconciled.
	if status, err := ledger.Status(context.Background()); err != nil || status.Unsettled != 1 {
		t.Fatalf("reservation was lost: %+v %v", status, err)
	}
}
