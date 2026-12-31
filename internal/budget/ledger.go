package budget

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/agent/openai"
	"github.com/tmeazell1/marmalade/internal/dbmigrate"
	"github.com/tmeazell1/marmalade/internal/obs"
	_ "modernc.org/sqlite"
)

// These deliberately overestimate the published GPT-6 Luna long-context rates,
// including an additional cache-write allowance. Money is stored in nanodollars.
const (
	modelName          = "gpt-6-luna"
	maxInputTokens     = int64(1050000)
	inputNanoPerToken  = int64(450)
	outputNanoPerToken = int64(750)
)

func SupportsModel(model string) bool { return model == modelName }

// MaxReservationUSD is the most one model request can reserve for the given output limit.
func MaxReservationUSD(maxOutputTokens int) float64 {
	return float64(maxInputTokens*inputNanoPerToken+int64(maxOutputTokens)*outputNanoPerToken) / 1e9
}

// EstimateReportedUsageUSD applies the current conservative rates to reported
// token counts. It is not a provider invoice or a durable ledger charge.
func EstimateReportedUsageUSD(input, output int64) (float64, error) {
	if input < 0 || output < 0 {
		return 0, fmt.Errorf("invalid token usage")
	}
	return (float64(input)*float64(inputNanoPerToken) + float64(output)*float64(outputNanoPerToken)) / 1e9, nil
}

type Ledger struct {
	db       *sql.DB
	maxNanos int64
	now      func() time.Time
	// WarningLogger is configured before the ledger is used concurrently.
	WarningLogger *slog.Logger
	warningMu     sync.Mutex
	warningMonth  string
	warnedCharged bool
	warnedTotal   bool
	Metrics       interface {
		ObserveCharge(outcome string, usd float64)
	}
}

// How a reservation was settled. Provider-reported usage has token counts;
// operator-verified amounts come from a manual reconciliation and do not.
const (
	outcomeProvider = "provider_usage"
	outcomeExceeded = "exceeded"
	outcomeVerified = "operator_verified"
)

// migrations are append-only. Version 1 is the original schema (idempotent so
// it adopts existing ledgers); later versions must only add to it.
var migrations = []dbmigrate.Step{
	{
		`CREATE TABLE IF NOT EXISTS reservations (
			id INTEGER PRIMARY KEY,
			month TEXT NOT NULL,
			model TEXT NOT NULL,
			amount_nano INTEGER NOT NULL CHECK(amount_nano >= 0),
			output_limit INTEGER NOT NULL,
			state TEXT NOT NULL CHECK(state IN ('reserved','settled')),
			created_at TEXT NOT NULL,
			input_tokens INTEGER,
			output_tokens INTEGER
		)`,
		`CREATE INDEX IF NOT EXISTS reservations_month ON reservations(month)`,
	},
	{
		`ALTER TABLE reservations ADD COLUMN settled_at TEXT`,
		`ALTER TABLE reservations ADD COLUMN outcome TEXT`,
		// Earlier rows cannot distinguish an over-limit settlement; token counts show their source.
		`UPDATE reservations SET outcome = 'provider_usage' WHERE state = 'settled' AND input_tokens IS NOT NULL`,
		`UPDATE reservations SET outcome = 'operator_verified' WHERE state = 'settled' AND input_tokens IS NULL`,
	},
	{
		`ALTER TABLE reservations ADD COLUMN request_id TEXT NOT NULL DEFAULT ''`,
		`CREATE UNIQUE INDEX reservations_request_id ON reservations(request_id) WHERE request_id <> ''`,
	},
}

func Open(path string, monthlyUSD float64) (*Ledger, error) {
	if path == "" || math.IsNaN(monthlyUSD) || math.IsInf(monthlyUSD, 0) || monthlyUSD <= 0 || monthlyUSD > 1e9 {
		return nil, fmt.Errorf("a valid budget database path and positive monthly budget are required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("could not create budget directory: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("could not open budget database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout=10000`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("could not initialize budget database: %w", err)
	}
	if err := dbmigrate.Apply(context.Background(), db, migrations); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("could not initialize budget database: %w", err)
	}
	return &Ledger{db: db, maxNanos: int64(math.Floor(monthlyUSD * 1e9)), now: time.Now}, nil
}

func (l *Ledger) Close() error { return l.db.Close() }

func (l *Ledger) Reserve(ctx context.Context, model string, requestBytes, maxOutputTokens int) (openai.Reservation, error) {
	if model != modelName {
		return nil, fmt.Errorf("no budget pricing profile for model %q", model)
	}
	if requestBytes < 1 || requestBytes > 256*1024 || maxOutputTokens < 1 || maxOutputTokens > 4096 {
		return nil, fmt.Errorf("invalid request limits")
	}
	ctx, requestID, err := obs.Ensure(ctx, obs.Model)
	if err != nil {
		return nil, err
	}
	if !obs.ValidID(requestID) {
		return nil, fmt.Errorf("invalid model request correlation ID")
	}
	amount := maxInputTokens*inputNanoPerToken + int64(maxOutputTokens)*outputNanoPerToken
	now := l.now().UTC()
	month := now.Format("2006-01")
	res, err := l.db.ExecContext(ctx, `INSERT INTO reservations(month, model, amount_nano, output_limit, state, created_at, request_id)
		SELECT ?, ?, ?, ?, 'reserved', ?, ?
		WHERE COALESCE((SELECT SUM(amount_nano) FROM reservations WHERE month = ? OR state = 'reserved'), 0) <= ? - ?`,
		month, model, amount, maxOutputTokens, now.Format(time.RFC3339Nano), requestID, month, l.maxNanos, amount)
	if err != nil {
		return nil, fmt.Errorf("budget reservation failed: %w", err)
	}
	count, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("could not verify budget reservation: %w", err)
	}
	if count != 1 {
		return nil, agent.ErrBudgetLimit
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("could not identify budget reservation: %w", err)
	}
	l.checkWarningAfterChange(ctx)
	return &reservation{ledger: l, id: id, amount: amount, outputLimit: maxOutputTokens}, nil
}

type reservation struct {
	ledger      *Ledger
	id          int64
	amount      int64
	outputLimit int
}

func (r *reservation) Settle(ctx context.Context, usage openai.Usage) error {
	if usage.InputTokens < 1 || usage.OutputTokens < 0 {
		return fmt.Errorf("invalid token usage; reservation retained")
	}
	// Unexpectedly large usage is recorded at least above the budget to stop
	// further calls, rather than allowing integer overflow or under-accounting.
	amount := r.ledger.maxNanos + 1
	if int64(usage.InputTokens) <= math.MaxInt64/inputNanoPerToken &&
		int64(usage.OutputTokens) <= (math.MaxInt64-int64(usage.InputTokens)*inputNanoPerToken)/outputNanoPerToken {
		amount = int64(usage.InputTokens)*inputNanoPerToken + int64(usage.OutputTokens)*outputNanoPerToken
	}
	exceeded := amount > r.amount || usage.InputTokens > int(maxInputTokens) || usage.OutputTokens > r.outputLimit
	if exceeded && amount <= r.ledger.maxNanos {
		amount = r.ledger.maxNanos + 1
	}
	outcome := outcomeProvider
	if exceeded {
		outcome = outcomeExceeded
	}
	now := r.ledger.now().UTC()
	result, err := r.ledger.db.ExecContext(ctx, `UPDATE reservations SET month=?, amount_nano=?, state='settled', input_tokens=?, output_tokens=?, settled_at=?, outcome=? WHERE id=? AND state='reserved'`,
		now.Format("2006-01"), amount, usage.InputTokens, usage.OutputTokens, now.Format(time.RFC3339Nano), outcome, r.id)
	if err != nil {
		return fmt.Errorf("budget settlement failed; reservation retained: %w", err)
	}
	updated, err := result.RowsAffected()
	if err != nil || updated != 1 {
		return fmt.Errorf("budget reservation already settled or unavailable")
	}
	if r.ledger.Metrics != nil {
		r.ledger.Metrics.ObserveCharge(outcome, float64(amount)/1e9)
	}
	r.ledger.checkWarningAfterChange(ctx)
	if exceeded {
		return fmt.Errorf("reported usage exceeded reserved limits")
	}
	return nil
}

type Status struct {
	Month       string
	ChargedUSD  float64
	ReservedUSD float64
	LimitUSD    float64
	Unsettled   int
}

// CheckWarning logs an owner-facing warning at 80% of the monthly limit.
// The total includes unsettled reservations, which can later decrease.
func (l *Ledger) CheckWarning(ctx context.Context) error {
	if l.WarningLogger == nil {
		return nil
	}
	l.warningMu.Lock()
	defer l.warningMu.Unlock()
	status, err := l.Status(ctx)
	if err != nil {
		return err
	}
	if status.Month != l.warningMonth {
		l.warningMonth, l.warnedCharged, l.warnedTotal = status.Month, false, false
	}
	if !l.warnedCharged && status.ChargedUSD >= status.LimitUSD*0.8 {
		l.WarningLogger.Warn("monthly model spending is at least 80% of the budget")
		l.warnedCharged = true
	}
	if !l.warnedTotal && status.ChargedUSD+status.ReservedUSD >= status.LimitUSD*0.8 {
		l.WarningLogger.Warn("model spending and unsettled reservations are at least 80% of the monthly budget")
		l.warnedTotal = true
	}
	return nil
}

func (l *Ledger) checkWarningAfterChange(ctx context.Context) {
	if err := l.CheckWarning(ctx); err != nil && l.WarningLogger != nil {
		l.WarningLogger.Error("could not check monthly budget warning")
	}
}

type Pending struct {
	ID        int64
	CreatedAt string
	AmountUSD float64
	RequestID string
}

func (l *Ledger) Pending(ctx context.Context) ([]Pending, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id, created_at, amount_nano, request_id FROM reservations WHERE state='reserved' ORDER BY id LIMIT 100`)
	if err != nil {
		return nil, fmt.Errorf("could not list reservations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var pending []Pending
	for rows.Next() {
		var item Pending
		var nanos int64
		if err := rows.Scan(&item.ID, &item.CreatedAt, &nanos, &item.RequestID); err != nil {
			return nil, fmt.Errorf("could not read reservation: %w", err)
		}
		item.AmountUSD = float64(nanos) / 1e9
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not read reservations: %w", err)
	}
	return pending, nil
}

// Reconcile records an operator-verified amount for an unsettled reservation.
func (l *Ledger) Reconcile(ctx context.Context, id int64, costUSD float64) error {
	if id < 1 || math.IsNaN(costUSD) || math.IsInf(costUSD, 0) || costUSD < 0 || costUSD > 1e9 {
		return fmt.Errorf("invalid reservation ID or verified cost")
	}
	nanos := int64(math.Ceil(costUSD * 1e9))
	now := l.now().UTC()
	month := now.Format("2006-01")
	result, err := l.db.ExecContext(ctx, `UPDATE reservations SET month=?, amount_nano=?, state='settled', settled_at=?, outcome=?
		WHERE id=? AND state='reserved' AND julianday(created_at) <= julianday(?)`,
		month, nanos, now.Format(time.RFC3339Nano), outcomeVerified, id, now.Add(-5*time.Minute).Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("could not reconcile reservation: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return fmt.Errorf("reservation is not pending, does not exist, or is less than five minutes old")
	}
	return nil
}

// ModelUsage summarizes settled requests for one model in one UTC month.
// Token counts cover only provider-reported usage; operator-verified
// reconciliations have no token data, so totals understate usage by them.
// EstimatedUSD is the ledger's conservative charge, not an invoice.
type ModelUsage struct {
	Model            string
	Requests         int
	ProviderReported int
	OperatorVerified int
	OverReservation  int
	InputTokens      int64
	OutputTokens     int64
	EstimatedUSD     float64
}

var monthPattern = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)

// Usage returns settled usage by model for a UTC month ("2006-01"; empty means the current month).
func (l *Ledger) Usage(ctx context.Context, month string) (string, []ModelUsage, error) {
	if month == "" {
		month = l.now().UTC().Format("2006-01")
	}
	if !monthPattern.MatchString(month) {
		return "", nil, fmt.Errorf("month must look like 2006-01")
	}
	rows, err := l.db.QueryContext(ctx, `SELECT model, COUNT(*),
		COALESCE(SUM(outcome IN ('provider_usage','exceeded')), 0),
		COALESCE(SUM(outcome = 'operator_verified'), 0),
		COALESCE(SUM(outcome = 'exceeded'), 0),
		COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0), COALESCE(SUM(amount_nano), 0)
		FROM reservations WHERE state = 'settled' AND month = ? GROUP BY model ORDER BY model`, month)
	if err != nil {
		return "", nil, fmt.Errorf("could not read usage: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var usage []ModelUsage
	for rows.Next() {
		var u ModelUsage
		var nanos int64
		if err := rows.Scan(&u.Model, &u.Requests, &u.ProviderReported, &u.OperatorVerified, &u.OverReservation, &u.InputTokens, &u.OutputTokens, &nanos); err != nil {
			return "", nil, fmt.Errorf("could not read usage: %w", err)
		}
		u.EstimatedUSD = float64(nanos) / 1e9
		usage = append(usage, u)
	}
	if err := rows.Err(); err != nil {
		return "", nil, fmt.Errorf("could not read usage: %w", err)
	}
	return month, usage, nil
}

func (l *Ledger) Status(ctx context.Context) (Status, error) {
	month := l.now().UTC().Format("2006-01")
	var settled, reserved int64
	var unsettled int
	err := l.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN state='settled' THEN amount_nano ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN state='reserved' THEN amount_nano ELSE 0 END), 0),
		COUNT(CASE WHEN state='reserved' THEN 1 END)
		FROM reservations WHERE month=? OR state='reserved'`, month).Scan(&settled, &reserved, &unsettled)
	if err != nil {
		return Status{}, fmt.Errorf("could not read budget status: %w", err)
	}
	return Status{Month: month, ChargedUSD: float64(settled) / 1e9, ReservedUSD: float64(reserved) / 1e9, LimitUSD: float64(l.maxNanos) / 1e9, Unsettled: unsettled}, nil
}
