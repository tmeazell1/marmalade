package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/bcrypt"

	"github.com/tmeazell1/marmalade/internal/household"
)

var ErrAccountNotFound = errors.New("household account not found")
var ErrHouseholdSessionInvalid = errors.New("household session is no longer valid")

type HouseholdAccount struct {
	Name              string
	PasswordHash      string `json:"-"`
	Disabled          bool
	CredentialVersion int64 `json:"-"`
}

// ConsumeHouseholdMessage atomically reserves one message for the current UTC day.
func (s *Store) ConsumeHouseholdMessage(ctx context.Context, principal HouseholdActionPrincipal, now time.Time, limit int) (bool, error) {
	if !validAccountName(principal.Name) || principal.CredentialVersion <= 0 || now.IsZero() || limit <= 0 {
		return false, fmt.Errorf("invalid household message reservation")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("could not begin household message reservation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var name string
	var disabled bool
	var version int64
	err = tx.QueryRowContext(ctx, `SELECT name, disabled, credential_version FROM household_accounts WHERE name = ?`, principal.Name).Scan(&name, &disabled, &version)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (name != principal.Name || disabled || version != principal.CredentialVersion)) {
		return false, ErrHouseholdSessionInvalid
	}
	if err != nil {
		return false, fmt.Errorf("could not verify household account: %w", err)
	}
	day := now.UTC().Format("2006-01-02")
	if _, err := tx.ExecContext(ctx, `DELETE FROM household_daily_messages WHERE day < ?`, now.UTC().AddDate(0, 0, -7).Format("2006-01-02")); err != nil {
		return false, fmt.Errorf("could not prune household message reservations: %w", err)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO household_daily_messages(name, day, message_count) VALUES (?, ?, 1)
		ON CONFLICT(name, day) DO UPDATE SET message_count = message_count + 1 WHERE message_count < ?`, name, day, limit)
	if err != nil {
		return false, fmt.Errorf("could not reserve household message: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("could not read household message reservation: %w", err)
	}
	if changed < 0 || changed > 1 {
		return false, fmt.Errorf("invalid household message reservation result")
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("could not finish household message reservation: %w", err)
	}
	return changed == 1, nil
}

func validAccountName(name string) bool {
	if name == "" || len(name) > 128 || strings.TrimSpace(name) != name {
		return false
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != ' ' && r != '-' && r != '\'' {
			return false
		}
	}
	return true
}

func validPasswordHash(hash string) bool {
	cost, err := bcrypt.Cost([]byte(hash))
	return err == nil && cost >= bcrypt.DefaultCost
}

func (s *Store) CreateHouseholdAccount(ctx context.Context, name, passwordHash string) error {
	if !validAccountName(name) || !validPasswordHash(passwordHash) {
		return fmt.Errorf("invalid household account")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin household account creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT name FROM household_accounts`)
	if err != nil {
		return fmt.Errorf("could not check household accounts: %w", err)
	}
	names := []string{name}
	for rows.Next() {
		var existing string
		if err := rows.Scan(&existing); err != nil {
			_ = rows.Close()
			return fmt.Errorf("could not check household accounts: %w", err)
		}
		names = append(names, existing)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("could not check household accounts: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("could not finish household account check: %w", err)
	}
	if _, err := household.UniqueRequesterLabel(name, names); err != nil {
		return fmt.Errorf("invalid household account: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO household_accounts(name, password_hash) VALUES (?, ?)`, name, passwordHash); err != nil {
		return fmt.Errorf("could not create household account: %w", err)
	}
	if err := appendHouseholdAdminAudit(ctx, tx, "account_created", name, time.Now()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit household account creation: %w", err)
	}
	return nil
}

func (s *Store) HouseholdAccount(ctx context.Context, name string) (HouseholdAccount, error) {
	var account HouseholdAccount
	err := s.db.QueryRowContext(ctx, `SELECT name, password_hash, disabled, credential_version
		FROM household_accounts WHERE name = ?`, name).
		Scan(&account.Name, &account.PasswordHash, &account.Disabled, &account.CredentialVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return HouseholdAccount{}, ErrAccountNotFound
	}
	if err != nil {
		return HouseholdAccount{}, fmt.Errorf("could not read household account: %w", err)
	}
	return account, nil
}

func (s *Store) HouseholdAccounts(ctx context.Context) ([]HouseholdAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, disabled FROM household_accounts ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("could not list household accounts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var accounts []HouseholdAccount
	for rows.Next() {
		var account HouseholdAccount
		if err := rows.Scan(&account.Name, &account.Disabled); err != nil {
			return nil, fmt.Errorf("could not list household accounts: %w", err)
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not list household accounts: %w", err)
	}
	return accounts, nil
}

func (s *Store) ResetHouseholdPassword(ctx context.Context, name, passwordHash string) error {
	if !validAccountName(name) || !validPasswordHash(passwordHash) {
		return fmt.Errorf("invalid household account")
	}
	return s.updateHouseholdAccount(ctx, name, "password_reset", `UPDATE household_accounts SET password_hash = ?,
		credential_version = credential_version + 1 WHERE name = ?`, passwordHash, name)
}

func (s *Store) SetHouseholdAccountDisabled(ctx context.Context, name string, disabled bool) error {
	if !validAccountName(name) {
		return fmt.Errorf("invalid household account")
	}
	action := "account_enabled"
	if disabled {
		action = "account_disabled"
	}
	return s.updateHouseholdAccount(ctx, name, action, `UPDATE household_accounts SET disabled = ?,
		credential_version = credential_version + 1 WHERE name = ?`, disabled, name)
}

func (s *Store) RevokeHouseholdSessions(ctx context.Context, name string) error {
	if !validAccountName(name) {
		return fmt.Errorf("invalid household account")
	}
	return s.updateHouseholdAccount(ctx, name, "sessions_revoked", `UPDATE household_accounts SET
		credential_version = credential_version + 1 WHERE name = ?`, name)
}

func (s *Store) updateHouseholdAccount(ctx context.Context, name, action, query string, args ...any) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin household account update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("could not update household account: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not update household account: %w", err)
	}
	if count != 1 {
		return ErrAccountNotFound
	}
	if err := appendHouseholdAdminAudit(ctx, tx, action, name, time.Now()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit household account update: %w", err)
	}
	return nil
}

func appendHouseholdAdminAudit(ctx context.Context, tx *sql.Tx, action, name string, now time.Time) error {
	switch action {
	case "account_created", "password_reset", "account_disabled", "account_enabled", "sessions_revoked":
	default:
		return fmt.Errorf("invalid household administrator audit action")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO household_admin_audit
		(actor, action, account_name, occurred_at) VALUES ('owner-cli', ?, ?, ?)`,
		action, name, now.UTC().UnixMilli()); err != nil {
		return fmt.Errorf("could not record household administrator action: %w", err)
	}
	return nil
}

func (s *Store) RecordHouseholdAdminListing(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not begin household administrator audit: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO household_admin_audit
		(actor, action, account_name, occurred_at) VALUES ('owner-cli', 'accounts_listed', '', ?)`,
		time.Now().UTC().UnixMilli()); err != nil {
		return fmt.Errorf("could not record household administrator listing: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit household administrator listing: %w", err)
	}
	return nil
}

func (s *Store) HouseholdAdminAuditEvents(ctx context.Context) ([]HouseholdAdminAuditEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, actor, action, account_name, occurred_at
		FROM household_admin_audit ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("could not read household administrator audit: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var events []HouseholdAdminAuditEvent
	for rows.Next() {
		var event HouseholdAdminAuditEvent
		var occurredAt int64
		if err := rows.Scan(&event.ID, &event.Actor, &event.Action, &event.AccountName, &occurredAt); err != nil {
			return nil, fmt.Errorf("could not read household administrator audit event: %w", err)
		}
		event.OccurredAt = time.UnixMilli(occurredAt).UTC()
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("could not enumerate household administrator audit: %w", err)
	}
	return events, nil
}
