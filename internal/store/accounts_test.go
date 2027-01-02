package store

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestHouseholdAccountsPersistAndTrackCredentialChanges(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("temporary-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateHouseholdAccount(ctx, "Alice", string(hash)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateHouseholdAccount(ctx, "alice", string(hash)); err == nil {
		t.Fatal("duplicate account accepted")
	}
	if err := s.CreateHouseholdAccount(ctx, "Alice Smith", string(hash)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateHouseholdAccount(ctx, "Alice-Smith", string(hash)); err == nil {
		t.Fatal("account with an ambiguous requester label was accepted")
	}
	account, err := s.HouseholdAccount(ctx, "alice")
	if err != nil || account.Name != "Alice" || account.Disabled || account.CredentialVersion != 1 {
		t.Fatalf("unexpected account: %+v %v", account, err)
	}
	if err := s.ResetHouseholdPassword(ctx, "Alice", string(hash)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetHouseholdAccountDisabled(ctx, "Alice", true); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeHouseholdSessions(ctx, "Alice"); err != nil {
		t.Fatal(err)
	}
	account, err = s.HouseholdAccount(ctx, "Alice")
	if err != nil || !account.Disabled || account.CredentialVersion != 4 {
		t.Fatalf("account update failed: %+v %v", account, err)
	}
	accounts, err := s.HouseholdAccounts(ctx)
	if err != nil || len(accounts) != 2 || accounts[0].PasswordHash != "" || accounts[1].PasswordHash != "" {
		t.Fatalf("account listing exposed credentials or lost account: %+v %v", accounts, err)
	}
	audit, err := s.HouseholdAdminAuditEvents(ctx)
	wantActions := []string{"account_created", "account_created", "password_reset", "account_disabled", "sessions_revoked"}
	if err != nil || len(audit) != len(wantActions) {
		t.Fatalf("household administrator audit is incomplete: %+v %v", audit, err)
	}
	for i, action := range wantActions {
		if audit[i].Actor != "owner-cli" || audit[i].Action != action || audit[i].AccountName == "" || audit[i].OccurredAt.IsZero() {
			t.Fatalf("unexpected household administrator audit event %d: %+v", i, audit[i])
		}
	}
	if err := s.SetHouseholdAccountDisabled(ctx, "missing", true); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("missing account update: %v", err)
	}
	audit, err = s.HouseholdAdminAuditEvents(ctx)
	if err != nil || len(audit) != len(wantActions) {
		t.Fatalf("failed account update was audited as successful: %+v %v", audit, err)
	}
	if err := s.CreateHouseholdAccount(ctx, "Bob", "plaintext"); err == nil {
		t.Fatal("plaintext password was accepted")
	}
}

func TestHouseholdDailyMessageLimitIsAtomicAndPersistent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("temporary-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Alice", "Bob"} {
		if err := first.CreateHouseholdAccount(ctx, name, string(hash)); err != nil {
			t.Fatal(err)
		}
	}
	principal := HouseholdActionPrincipal{Name: "Alice", CredentialVersion: 1}
	now := time.Date(2026, 12, 30, 23, 0, 0, 0, time.UTC)
	type outcome struct {
		allowed bool
		err     error
	}
	results := make(chan outcome, 20)
	var group sync.WaitGroup
	for i := range 20 {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			target := first
			if i%2 != 0 {
				target = second
			}
			allowed, err := target.ConsumeHouseholdMessage(ctx, principal, now, 5)
			results <- outcome{allowed, err}
		}(i)
	}
	group.Wait()
	close(results)
	count := 0
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.allowed {
			count++
		}
	}
	if count != 5 {
		t.Fatalf("reserved %d messages; want 5", count)
	}
	if allowed, err := second.ConsumeHouseholdMessage(ctx, principal, now, 5); err != nil || allowed {
		t.Fatalf("limit not shared across stores: %v %v", allowed, err)
	}
	bob := HouseholdActionPrincipal{Name: "Bob", CredentialVersion: 1}
	if allowed, err := second.ConsumeHouseholdMessage(ctx, bob, now, 5); err != nil || !allowed {
		t.Fatalf("Alice's limit affected Bob: %v %v", allowed, err)
	}
	if allowed, err := second.ConsumeHouseholdMessage(ctx, principal, now.Add(2*time.Hour), 5); err != nil || !allowed {
		t.Fatalf("UTC day did not reset the limit: %v %v", allowed, err)
	}
	if err := first.RevokeHouseholdSessions(ctx, "Alice"); err != nil {
		t.Fatal(err)
	}
	if allowed, err := second.ConsumeHouseholdMessage(ctx, principal, now.Add(2*time.Hour), 5); allowed || !errors.Is(err, ErrHouseholdSessionInvalid) {
		t.Fatalf("revoked session consumed a message: %v %v", allowed, err)
	}
}

func TestConcurrentHouseholdAccountUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = s.Close() }()
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("temporary-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateHouseholdAccount(ctx, "Alice", string(hash)); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := range 10 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			target := s
			if i%2 == 1 {
				target = other
			}
			errs <- target.ResetHouseholdPassword(ctx, "Alice", string(hash))
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	account, err := s.HouseholdAccount(ctx, "Alice")
	if err != nil || account.CredentialVersion != 11 {
		t.Fatalf("concurrent updates lost: %+v %v", account, err)
	}
}

func TestConcurrentHouseholdAccountNamesCannotShareRequesterLabel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	hash, err := bcrypt.GenerateFromPassword([]byte("generated-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, entry := range []struct {
		state *Store
		name  string
	}{{first, "Jo Lee"}, {second, "Jo-Lee"}} {
		go func(state *Store, name string) {
			<-start
			results <- state.CreateHouseholdAccount(context.Background(), name, string(hash))
		}(entry.state, entry.name)
	}
	close(start)
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatalf("expected one account creation to succeed: %v, %v", a, b)
	}
	accounts, err := first.HouseholdAccounts(context.Background())
	if err != nil || len(accounts) != 1 {
		t.Fatalf("unexpected accounts after concurrent creation: %v %v", accounts, err)
	}
}
