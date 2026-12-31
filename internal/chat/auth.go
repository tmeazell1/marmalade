package chat

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/tmeazell1/marmalade/internal/household"
	"github.com/tmeazell1/marmalade/internal/store"
)

var errSessionInvalid = errors.New("session is no longer valid")

const (
	MinPasswordLength        = 12
	sessionCookie            = "marmalade_session"
	familyCookie             = "marmalade_family_session"
	sessionLifetime          = 12 * time.Hour
	maxFailures              = 5
	lockoutDuration          = time.Minute
	maxFamilySessions        = 128
	familyChatLimit          = 30
	familyChatWindow         = time.Minute
	familyPendingLimit       = 20
	familyGlobalPendingLimit = 32
	familyIPLoginLimit       = 20
	familyIPLoginWindow      = time.Minute
	familyMaxLoginIPs        = 1024
)

// auth keeps password sessions in memory; restarting the server signs everyone out.
type auth struct {
	password [sha256.Size]byte
	now      func() time.Time

	mu          sync.Mutex
	sessions    map[string]time.Time
	failures    int
	lockedUntil time.Time
}

func newAuth(password string) *auth {
	return &auth{password: sha256.Sum256([]byte(password)), now: time.Now, sessions: map[string]time.Time{}}
}

func randomToken() (string, error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(random), nil
}

func (a *auth) valid(req *http.Request) bool {
	cookie, err := req.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	expires, ok := a.sessions[cookie.Value]
	return ok && a.now().Before(expires)
}

// withValid serializes revocation with the final authorization and claim.
func (a *auth) withValid(req *http.Request, action func(func() (time.Time, bool)) error) error {
	cookie, err := req.Cookie(sessionCookie)
	if err != nil {
		return errSessionInvalid
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	check := func() (time.Time, bool) {
		now := a.now()
		expires, ok := a.sessions[cookie.Value]
		return now, ok && now.Before(expires)
	}
	if _, ok := check(); !ok {
		return errSessionInvalid
	}
	return action(check)
}

// login returns an HTTP status and, on success, a new session token.
func (a *auth) login(password string) (int, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if now.Before(a.lockedUntil) {
		return http.StatusTooManyRequests, ""
	}
	sum := sha256.Sum256([]byte(password))
	if subtle.ConstantTimeCompare(sum[:], a.password[:]) != 1 {
		a.failures++
		if a.failures >= maxFailures {
			a.failures, a.lockedUntil = 0, now.Add(lockoutDuration)
		}
		return http.StatusUnauthorized, ""
	}
	token, err := randomToken()
	if err != nil {
		return http.StatusInternalServerError, ""
	}
	for key, expires := range a.sessions {
		if !now.Before(expires) {
			delete(a.sessions, key)
		}
	}
	a.failures = 0
	a.sessions[token] = now.Add(sessionLifetime)
	return http.StatusOK, token
}

func (a *auth) logout(req *http.Request) {
	if cookie, err := req.Cookie(sessionCookie); err == nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.sessions, cookie.Value)
	}
}

func (a *auth) sessionRef(req *http.Request) string {
	cookie, err := req.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(cookie.Value))
	return hex.EncodeToString(sum[:])
}

func newCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteStrictMode}
}

type FamilyIdentity struct {
	ID       string
	Password string
}

type familyPrincipal struct {
	userID            string
	expires           time.Time
	credentialVersion int64
}

// FamilyAccountSource loads a stored account for prototype authentication.
type FamilyAccountSource interface {
	HouseholdAccount(context.Context, string) (store.HouseholdAccount, error)
	HouseholdAccounts(context.Context) ([]store.HouseholdAccount, error)
}

// familyAuth is intentionally separate from the admin password and admin cookie.
// It keeps identity in server-side sessions and never accepts a user ID as authorization.
type familyAuth struct {
	passwords     map[string][]byte
	dummyHash     []byte
	accounts      FamilyAccountSource
	now           func() time.Time
	mu            sync.Mutex
	sessions      map[string]familyPrincipal
	chats         map[string][]time.Time
	pending       map[string]int
	loginFailures map[string]familyLoginFailures
	loginIPs      map[string][]time.Time
	pendingTotal  int
}

type familyLoginFailures struct {
	failures    int
	last        time.Time
	lockedUntil time.Time
}

func newStoredFamilyAuth(accounts FamilyAccountSource) (*familyAuth, error) {
	if accounts == nil {
		return nil, fmt.Errorf("family account store is required")
	}
	a, err := newFamilyAuth(nil)
	if err != nil {
		return nil, err
	}
	a.accounts = accounts
	return a, nil
}

func newFamilyAuth(users []FamilyIdentity) (*familyAuth, error) {
	passwords := make(map[string][]byte, len(users))
	ids := make(map[string]bool, len(users))
	usedPasswords := make(map[string]bool, len(users))
	for _, user := range users {
		if len(user.ID) < 1 || len(user.ID) > 128 || strings.TrimSpace(user.ID) != user.ID ||
			strings.ContainsAny(user.ID, "\r\n") || len(user.Password) < MinPasswordLength ||
			len(user.Password) > 72 || ids[user.ID] || usedPasswords[user.Password] {
			return nil, fmt.Errorf("invalid family identity")
		}
		ids[user.ID] = true
		usedPasswords[user.Password] = true
	}
	for _, user := range users {
		hash, err := bcrypt.GenerateFromPassword([]byte(user.Password), bcrypt.DefaultCost)
		if err != nil {
			return nil, fmt.Errorf("could not initialize family identity: %w", err)
		}
		passwords[user.ID] = hash
	}
	dummyHash, err := bcrypt.GenerateFromPassword([]byte("marmalade-invalid-family-user"), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("could not initialize family authentication: %w", err)
	}
	return &familyAuth{passwords: passwords, dummyHash: dummyHash, now: time.Now, sessions: map[string]familyPrincipal{}, chats: map[string][]time.Time{}, pending: map[string]int{}, loginFailures: map[string]familyLoginFailures{}, loginIPs: map[string][]time.Time{}}, nil
}

func (a *familyAuth) login(userID, password string) (int, string) {
	return a.loginFrom(userID, password, "")
}

func (a *familyAuth) loginFrom(userID, password, clientIP string) (int, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if clientIP != "" {
		for ip, attempts := range a.loginIPs {
			recent := attempts[:0]
			for _, at := range attempts {
				if now.Sub(at) < familyIPLoginWindow {
					recent = append(recent, at)
				}
			}
			if len(recent) == 0 {
				delete(a.loginIPs, ip)
			} else {
				a.loginIPs[ip] = recent
			}
		}
		attempts, known := a.loginIPs[clientIP]
		if len(attempts) >= familyIPLoginLimit || (!known && len(a.loginIPs) >= familyMaxLoginIPs) {
			return http.StatusTooManyRequests, ""
		}
		a.loginIPs[clientIP] = append(attempts, now)
	}
	hash, ok := a.passwords[userID]
	var account store.HouseholdAccount
	if a.accounts != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var err error
		account, err = a.accounts.HouseholdAccount(ctx, userID)
		cancel()
		if err != nil && !errors.Is(err, store.ErrAccountNotFound) {
			log.Print("family account lookup failed")
			return http.StatusInternalServerError, ""
		}
		ok = err == nil && !account.Disabled
		if ok {
			hash = []byte(account.PasswordHash)
		}
	}
	if !ok {
		hash = a.dummyHash
	}
	key := ""
	if ok {
		if a.accounts != nil {
			key = account.Name
		} else {
			key = userID
		}
	}
	for name, attempt := range a.loginFailures {
		if !now.Before(attempt.lockedUntil) && now.Sub(attempt.last) >= lockoutDuration {
			delete(a.loginFailures, name)
		}
	}
	attempt := a.loginFailures[key]
	if now.Before(attempt.lockedUntil) {
		return http.StatusTooManyRequests, ""
	}
	passwordOK := false
	if len(password) <= 72 {
		err := bcrypt.CompareHashAndPassword(hash, []byte(password))
		if err != nil && !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			log.Print("family password verification failed")
			return http.StatusInternalServerError, ""
		}
		passwordOK = err == nil
	}
	if !ok || !passwordOK {
		attempt.failures++
		attempt.last = now
		if attempt.failures >= maxFailures {
			attempt.failures, attempt.lockedUntil = 0, now.Add(lockoutDuration)
		}
		a.loginFailures[key] = attempt
		return http.StatusUnauthorized, ""
	}
	for key, principal := range a.sessions {
		if !now.Before(principal.expires) {
			delete(a.sessions, key)
		}
	}
	if len(a.sessions) >= maxFamilySessions {
		return http.StatusTooManyRequests, ""
	}
	token, err := randomToken()
	if err != nil {
		return http.StatusInternalServerError, ""
	}
	delete(a.loginFailures, key)
	if a.accounts != nil {
		userID = account.Name
	}
	a.sessions[token] = familyPrincipal{userID: userID, expires: now.Add(sessionLifetime), credentialVersion: account.CredentialVersion}
	return http.StatusOK, token
}

func (a *familyAuth) principal(req *http.Request) (familyPrincipal, bool) {
	cookie, err := req.Cookie(familyCookie)
	if err != nil {
		return familyPrincipal{}, false
	}
	return a.principalToken(cookie.Value)
}

func (a *familyAuth) principalToken(token string) (familyPrincipal, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	principal, ok := a.sessions[token]
	if ok && !a.now().Before(principal.expires) {
		delete(a.sessions, token)
		ok = false
	}
	if ok && a.accounts != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		account, err := a.accounts.HouseholdAccount(ctx, principal.userID)
		cancel()
		if err != nil && !errors.Is(err, store.ErrAccountNotFound) {
			log.Print("family account lookup failed")
		}
		if err != nil || account.Disabled || account.CredentialVersion != principal.credentialVersion {
			delete(a.sessions, token)
			ok = false
		}
	}
	return principal, ok
}

func (a *familyAuth) seriesRequester(ctx context.Context, token string) (store.HouseholdActionPrincipal, string, error) {
	principal, ok := a.principalToken(token)
	if !ok || a.accounts == nil {
		return store.HouseholdActionPrincipal{}, "", errSessionInvalid
	}
	accounts, err := a.accounts.HouseholdAccounts(ctx)
	if err != nil {
		return store.HouseholdActionPrincipal{}, "", fmt.Errorf("could not verify household requester: %w", err)
	}
	names := make([]string, 0, len(accounts))
	for _, account := range accounts {
		names = append(names, account.Name)
	}
	label, err := household.UniqueRequesterLabel(principal.userID, names)
	if err != nil {
		return store.HouseholdActionPrincipal{}, "", fmt.Errorf("could not verify household requester: %w", err)
	}
	current, ok := a.principalToken(token)
	if !ok || current.userID != principal.userID || current.credentialVersion != principal.credentialVersion {
		return store.HouseholdActionPrincipal{}, "", errSessionInvalid
	}
	return store.HouseholdActionPrincipal{Name: principal.userID, CredentialVersion: principal.credentialVersion}, label, nil
}

// seriesActor keeps session checks inside proposal transactions independent of
// the account database, which may already be locked by that transaction.
func (a *familyAuth) seriesActor(token string) (seriesProposalActor, error) {
	principal, ok := a.principalToken(token)
	if !ok || a.accounts == nil {
		return seriesProposalActor{}, errSessionInvalid
	}
	sum := sha256.Sum256([]byte("family\x00" + token))
	actor := seriesProposalActor{
		sessionRef: hex.EncodeToString(sum[:]),
		household: &store.HouseholdActionPrincipal{
			Name: principal.userID, CredentialVersion: principal.credentialVersion,
		},
	}
	actor.withValid = func(action func(func() (time.Time, bool)) error) error {
		current, ok := a.principalToken(token)
		if !ok || current.userID != principal.userID || current.credentialVersion != principal.credentialVersion {
			return errSessionInvalid
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		check := func() (time.Time, bool) {
			now := a.now()
			current, ok := a.sessions[token]
			return now, ok && current.userID == principal.userID &&
				current.credentialVersion == principal.credentialVersion && now.Before(current.expires)
		}
		if _, ok := check(); !ok {
			return errSessionInvalid
		}
		return action(check)
	}
	return actor, nil
}

func (a *familyAuth) startChat(userID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending[userID] >= familyPendingLimit || a.pendingTotal >= familyGlobalPendingLimit {
		return false
	}
	now := a.now()
	cutoff := now.Add(-familyChatWindow)
	recent := a.chats[userID][:0]
	for _, at := range a.chats[userID] {
		if at.After(cutoff) {
			recent = append(recent, at)
		}
	}
	if len(recent) >= familyChatLimit {
		a.chats[userID] = recent
		return false
	}
	a.chats[userID] = append(recent, now)
	a.pending[userID]++
	a.pendingTotal++
	return true
}

func (a *familyAuth) finishChat(userID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending[userID] <= 0 || a.pendingTotal <= 0 {
		log.Print("family chat accounting mismatch")
		return
	}
	a.pendingTotal--
	if a.pending[userID] == 1 {
		delete(a.pending, userID)
	} else {
		a.pending[userID]--
	}
}

func (a *familyAuth) revokeToken(token string) {
	a.mu.Lock()
	delete(a.sessions, token)
	a.mu.Unlock()
}

func newFamilyCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: familyCookie, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteStrictMode}
}
