package budget

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent/openai"
)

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
	if _, err := restored.Reserve(context.Background(), modelName, 100, 100); err == nil {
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
