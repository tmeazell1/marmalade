package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/tmeazell1/marmalade/internal/store"
)

func TestUsersCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	run := func(args ...string) (int, string, string) {
		var out, diagnostics bytes.Buffer
		args = append([]string{"users", "--state-db", path}, args...)
		code := runIO(context.Background(), args, strings.NewReader(""), &out, &diagnostics)
		return code, out.String(), diagnostics.String()
	}
	code, out, diagnostics := run("--add", "Alice")
	if code != 0 {
		t.Fatalf("add failed: %s", diagnostics)
	}
	password := strings.TrimSpace(strings.TrimPrefix(out, "Password (shown once): "))
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	account, err := s.HouseholdAccount(context.Background(), "Alice")
	if err != nil || bcrypt.CompareHashAndPassword([]byte(account.PasswordHash), []byte(password)) != nil {
		t.Fatal("generated password was not stored as a matching hash")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if code, _, diagnostics := run("--disable", "Alice"); code != 0 {
		t.Fatalf("disable failed: %s", diagnostics)
	}
	if code, out, diagnostics := run("--list"); code != 0 || !strings.Contains(out, "Alice: disabled") || strings.Contains(out, password) {
		t.Fatalf("list failed: %s %s", out, diagnostics)
	}
	if code, out, diagnostics := run("--reset", "Alice"); code != 0 || strings.Contains(out, password) {
		t.Fatalf("reset failed: %s %s", out, diagnostics)
	}
	if code, out, diagnostics := run("--list"); code != 0 || !strings.Contains(out, "Alice: disabled") {
		t.Fatalf("reset re-enabled account: %s %s", out, diagnostics)
	}
	if code, _, diagnostics := run("--revoke", "Alice"); code != 0 {
		t.Fatalf("revoke failed: %s", diagnostics)
	}
	if code, _, _ := run("--add", "Alice"); code == 0 {
		t.Fatal("duplicate account accepted")
	}
	if code, _, _ := run("--add", "Bob", "--list"); code != 2 {
		t.Fatal("multiple operations accepted")
	}
	s, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	audit, err := s.HouseholdAdminAuditEvents(context.Background())
	want := []string{"account_created", "account_disabled", "accounts_listed", "password_reset", "accounts_listed", "sessions_revoked"}
	if err != nil || len(audit) != len(want) {
		t.Fatalf("administrator operations were not audited: %+v %v", audit, err)
	}
	for i, action := range want {
		if audit[i].Action != action || audit[i].Actor != "owner-cli" {
			t.Fatalf("administrator audit event %d = %+v, want action %q", i, audit[i], action)
		}
	}
}
