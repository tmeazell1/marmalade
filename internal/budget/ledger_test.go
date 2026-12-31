package budget

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/agent/openai"
)

func TestBudgetWarningsSeparateReservationsAndSettledSpending(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "budget.sqlite"), 0.5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	var log bytes.Buffer
	ledger.WarningLogger = slog.New(slog.NewTextHandler(&log, nil))
	reservation, err := ledger.Reserve(context.Background(), modelName, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "unsettled reservations") || strings.Contains(log.String(), "monthly model spending is") {
		t.Fatalf("reservation warning was missing or misleading: %s", log.String())
	}
	if err := reservation.Settle(context.Background(), openai.Usage{InputTokens: 900000}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "monthly model spending is") {
		t.Fatalf("settled spending warning missing: %s", log.String())
	}
	if err := ledger.CheckWarning(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Count(log.String(), "unsettled reservations") != 1 || strings.Count(log.String(), "monthly model spending is") != 1 {
		t.Fatalf("warnings repeated in the same process and month: %s", log.String())
	}
}

func TestReservationsPersistAndSettle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.sqlite")
	ledger, err := Open(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ledger.Reserve(context.Background(), modelName, 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	status, err := ledger.Status(context.Background())
	if err != nil || status.Unsettled != 1 || status.ReservedUSD < 0.47 {
		t.Fatalf("reservation not recorded: %+v %v", status, err)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	ledger, err = Open(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	status, err = ledger.Status(context.Background())
	if err != nil || status.Unsettled != 1 {
		t.Fatalf("reservation did not survive restart: %+v %v", status, err)
	}
	reservation, err := ledger.Reserve(context.Background(), modelName, 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := reservation.Settle(context.Background(), openai.Usage{InputTokens: 1000, OutputTokens: 50}); err != nil {
		t.Fatal(err)
	}
	status, err = ledger.Status(context.Background())
	if err != nil || status.Unsettled != 1 || status.ReservedUSD < 0.47 || status.ChargedUSD <= 0 {
		t.Fatalf("settlement not recorded: %+v %v", status, err)
	}
	if err := reservation.Settle(context.Background(), openai.Usage{InputTokens: 1000, OutputTokens: 50}); err == nil {
		t.Fatal("duplicate settlement was accepted")
	}
}

func TestStoppedLedgerBackupRetainsUnsettledReservation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "budget.sqlite")
	ledger, err := Open(path, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Reserve(context.Background(), modelName, 100, 100); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backup.sqlite")
	if err := os.WriteFile(backup, data, 0600); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(backup, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restored.Close() }()
	status, err := restored.Status(context.Background())
	if err != nil || status.Unsettled != 1 {
		t.Fatalf("restored reservation: %+v, %v", status, err)
	}
	if _, err := restored.Reserve(context.Background(), modelName, 100, 100); !errors.Is(err, agent.ErrBudgetLimit) {
		t.Fatal("restored reservation did not block overspending")
	}
}

func TestConcurrentReservationsCannotOverspend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.sqlite")
	first, err := Open(path, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	second, err := Open(path, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, ledger := range []*Ledger{first, second} {
		wg.Add(1)
		go func(l *Ledger) {
			defer wg.Done()
			<-start
			_, err := l.Reserve(context.Background(), modelName, 10, 100)
			results <- err
		}(ledger)
	}
	close(start)
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("expected one reservation, got %d", success)
	}
}

func TestBudgetFailsClosedAndResetsByUTCMonth(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "budget.sqlite"), 0.5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	ledger.now = func() time.Time { return time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC) }
	if _, err := ledger.Reserve(context.Background(), "unknown-model", 10, 100); err == nil {
		t.Fatal("unknown model was accepted")
	}
	reservation, err := ledger.Reserve(context.Background(), modelName, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Reserve(context.Background(), modelName, 10, 100); err == nil {
		t.Fatal("unsettled reservation did not block overspending")
	}
	ledger.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	if _, err := ledger.Reserve(context.Background(), modelName, 10, 100); err == nil {
		t.Fatal("unsettled reservation did not carry into new month")
	}
	if err := reservation.Settle(context.Background(), openai.Usage{InputTokens: 10, OutputTokens: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Reserve(context.Background(), modelName, 10, 100); err != nil {
		t.Fatalf("settled reservation did not release funds: %v", err)
	}
}

func TestFullDatabaseRetainsInterruptedReservation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.sqlite")
	ledger, err := Open(path, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	reservation, err := ledger.Reserve(context.Background(), modelName, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE pressure (data TEXT)`,
		`CREATE TRIGGER fill_on_settle BEFORE UPDATE ON reservations BEGIN INSERT INTO pressure VALUES (hex(zeroblob(524288))); END`,
	} {
		if _, err := ledger.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	var pages int
	if err := ledger.db.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.db.Exec(fmt.Sprintf(`PRAGMA max_page_count = %d`, pages)); err != nil {
		t.Fatal(err)
	}
	if err := reservation.Settle(context.Background(), openai.Usage{InputTokens: 10, OutputTokens: 10}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "full") {
		t.Fatalf("expected a full database error, got %v", err)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	ledger, err = Open(path, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	status, err := ledger.Status(context.Background())
	if err != nil || status.Unsettled != 1 {
		t.Fatalf("interrupted reservation was lost: %+v %v", status, err)
	}
	if _, err := ledger.Reserve(context.Background(), modelName, 10, 100); err == nil {
		t.Fatal("interrupted reservation did not block a new request")
	}
}

func TestExcessUsageBlocksFurtherRequests(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "budget.sqlite"), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	reservation, err := ledger.Reserve(context.Background(), modelName, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := reservation.Settle(context.Background(), openai.Usage{InputTokens: 100, OutputTokens: 101}); err == nil {
		t.Fatal("excess usage was accepted")
	}
	if _, err := ledger.Reserve(context.Background(), modelName, 10, 100); err == nil {
		t.Fatal("excess usage did not block subsequent requests")
	}
}

func TestHistoricalChargesSurvivePricingProfileChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.sqlite")
	ledger, err := Open(path, 0.9)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ledger.now = func() time.Time { return now }
	// Simulate reservations recorded by an earlier release with different prices.
	_, err = ledger.db.Exec(`INSERT INTO reservations(month, model, amount_nano, output_limit, state, created_at, input_tokens, output_tokens, outcome)
			VALUES (?, ?, 300000000, 100, 'settled', ?, 1000, 20, 'provider_usage'),
			       (?, ?, 200000000, 100, 'reserved', ?, NULL, NULL, NULL)`,
		"2026-12", modelName, now.Format(time.RFC3339Nano), "2026-11", modelName, now.AddDate(0, -1, 0).Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	ledger, err = Open(path, 0.9)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	ledger.now = func() time.Time { return now }
	status, err := ledger.Status(context.Background())
	if err != nil || status.ChargedUSD != 0.3 || status.ReservedUSD != 0.2 || status.Unsettled != 1 {
		t.Fatalf("historical prices changed after reopening: %+v %v", status, err)
	}
	if _, err := ledger.Reserve(context.Background(), modelName, 10, 100); err == nil {
		t.Fatal("historical charges and unsettled reservation did not block overspending")
	}
}
