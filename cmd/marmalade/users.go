package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"

	"golang.org/x/crypto/bcrypt"

	"github.com/tmeazell1/marmalade/internal/store"
)

func runUsers(ctx context.Context, o options, out, errOut io.Writer) int {
	actions := 0
	for _, name := range []string{o.addUser, o.resetUser, o.disableUser, o.enableUser, o.revokeUser} {
		if name != "" {
			actions++
		}
	}
	if o.listUsers {
		actions++
	}
	if actions != 1 {
		report(errOut, "Choose exactly one account operation; use users -h for options.")
		return 2
	}
	path, err := dataPath(o.statePath, "state.sqlite")
	if err != nil {
		report(errOut, "Account error:", err)
		return 1
	}
	state, err := store.Open(path)
	if err != nil {
		report(errOut, "Account error:", err)
		return 1
	}
	defer func() { _ = state.Close() }()

	if o.listUsers {
		accounts, err := state.HouseholdAccounts(ctx)
		if err != nil {
			report(errOut, "Account error:", err)
			return 1
		}
		if len(accounts) == 0 {
			_, err = fmt.Fprintln(out, "No household accounts.")
		}
		for _, account := range accounts {
			status := "enabled"
			if account.Disabled {
				status = "disabled"
			}
			if _, err = fmt.Fprintf(out, "%s: %s\n", account.Name, status); err != nil {
				break
			}
		}
		if err != nil {
			report(errOut, "Could not write account list.")
			return 1
		}
		return 0
	}
	if o.disableUser != "" || o.enableUser != "" || o.revokeUser != "" {
		name, disabled := o.disableUser, true
		if o.enableUser != "" {
			name, disabled = o.enableUser, false
		}
		if o.revokeUser != "" {
			err = state.RevokeHouseholdSessions(ctx, o.revokeUser)
		} else {
			err = state.SetHouseholdAccountDisabled(ctx, name, disabled)
		}
		if err != nil {
			report(errOut, "Account error:", err)
			return 1
		}
		if _, err := fmt.Fprintln(out, "Account updated."); err != nil {
			report(errOut, "Account was updated but the result could not be displayed.")
			return 1
		}
		return 0
	}

	passwordBytes := make([]byte, 24)
	if _, err := rand.Read(passwordBytes); err != nil {
		report(errOut, "Could not generate an account password.")
		return 1
	}
	password := base64.RawURLEncoding.EncodeToString(passwordBytes)
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		report(errOut, "Could not protect the account password.")
		return 1
	}
	if o.addUser != "" {
		err = state.CreateHouseholdAccount(ctx, o.addUser, string(hash))
	} else {
		err = state.ResetHouseholdPassword(ctx, o.resetUser, string(hash))
	}
	if err != nil {
		report(errOut, "Account error:", err)
		return 1
	}
	if _, err := fmt.Fprintf(out, "Password (shown once): %s\n", password); err != nil {
		report(errOut, "Account was updated but its password could not be displayed; reset it again.")
		return 1
	}
	return 0
}
