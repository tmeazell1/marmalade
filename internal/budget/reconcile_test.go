package budget

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestReconciliationRequiresOldPendingReservation(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "budget.sqlite"), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	now := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)
	ledger.now = func() time.Time { return now }
	if _, err := ledger.Reserve(context.Background(), modelName, 10, 100); err != nil {
		t.Fatal(err)
	}
	pending, err := ledger.Pending(context.Background())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending reservation not listed: %+v %v", pending, err)
	}
	id := pending[0].ID
	if err := ledger.Reconcile(context.Background(), id, 0.01); err == nil {
		t.Fatal("recent reservation was reconciled")
	}
	now = now.Add(6 * time.Minute)
	if err := ledger.Reconcile(context.Background(), id, 0.01); err != nil {
		t.Fatal(err)
	}
	status, err := ledger.Status(context.Background())
	if err != nil || status.Unsettled != 0 || status.ChargedUSD < 0.01 {
		t.Fatalf("verified cost not carried into current month: %+v %v", status, err)
	}
	if err := ledger.Reconcile(context.Background(), id, 0); err == nil {
		t.Fatal("already-settled reservation was changed")
	}
}
