package budget

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent/openai"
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

type Ledger struct {
	db       *sql.DB
	maxNanos int64
	now      func() time.Time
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
	for _, statement := range []string{
		`PRAGMA busy_timeout=10000`,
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
	} {
		if _, err := db.Exec(statement); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("could not initialize budget database: %w", err)
		}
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
	amount := maxInputTokens*inputNanoPerToken + int64(maxOutputTokens)*outputNanoPerToken
	now := l.now().UTC()
	month := now.Format("2006-01")
	res, err := l.db.ExecContext(ctx, `INSERT INTO reservations(month, model, amount_nano, output_limit, state, created_at)
		SELECT ?, ?, ?, ?, 'reserved', ?
		WHERE COALESCE((SELECT SUM(amount_nano) FROM reservations WHERE month = ? OR state = 'reserved'), 0) <= ? - ?`,
		month, model, amount, maxOutputTokens, now.Format(time.RFC3339Nano), month, l.maxNanos, amount)
	if err != nil {
		return nil, fmt.Errorf("budget reservation failed: %w", err)
	}
	count, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("could not verify budget reservation: %w", err)
	}
	if count != 1 {
		return nil, fmt.Errorf("monthly budget has insufficient unreserved funds")
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("could not identify budget reservation: %w", err)
	}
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
	month := r.ledger.now().UTC().Format("2006-01")
	result, err := r.ledger.db.ExecContext(ctx, `UPDATE reservations SET month=?, amount_nano=?, state='settled', input_tokens=?, output_tokens=? WHERE id=? AND state='reserved'`,
		month, amount, usage.InputTokens, usage.OutputTokens, r.id)
	if err != nil {
		return fmt.Errorf("budget settlement failed; reservation retained: %w", err)
	}
	updated, err := result.RowsAffected()
	if err != nil || updated != 1 {
		return fmt.Errorf("budget reservation already settled or unavailable")
	}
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

type Pending struct {
	ID        int64
	CreatedAt string
	AmountUSD float64
}

func (l *Ledger) Pending(ctx context.Context) ([]Pending, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id, created_at, amount_nano FROM reservations WHERE state='reserved' ORDER BY id LIMIT 100`)
	if err != nil {
		return nil, fmt.Errorf("could not list reservations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var pending []Pending
	for rows.Next() {
		var item Pending
		var nanos int64
		if err := rows.Scan(&item.ID, &item.CreatedAt, &nanos); err != nil {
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
	result, err := l.db.ExecContext(ctx, `UPDATE reservations SET month=?, amount_nano=?, state='settled'
		WHERE id=? AND state='reserved' AND julianday(created_at) <= julianday(?)`,
		month, nanos, id, now.Add(-5*time.Minute).Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("could not reconcile reservation: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return fmt.Errorf("reservation is not pending, does not exist, or is less than five minutes old")
	}
	return nil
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
