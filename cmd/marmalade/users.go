package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"math/big"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/tmeazell1/marmalade/internal/store"
)

// newAccountPassword returns 16 random characters in groups of four, without
// lookalikes, so it can be typed on a phone (about 79 bits).
func newAccountPassword() (string, error) {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	var password strings.Builder
	for i := range 16 {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		if i > 0 && i%4 == 0 {
			password.WriteByte('-')
		}
		password.WriteByte(alphabet[n.Int64()])
	}
	return password.String(), nil
}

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
		if err := state.RecordHouseholdAdminListing(ctx); err != nil {
			report(errOut, "Account audit error:", err)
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

	password, err := newAccountPassword()
	if err != nil {
		report(errOut, "Could not generate an account password.")
		return 1
	}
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
