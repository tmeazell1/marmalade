package chat

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

var errSessionInvalid = errors.New("session is no longer valid")

const (
	MinPasswordLength  = 12
	sessionCookie      = "marmalade_session"
	familyCookie       = "marmalade_family_session"
	sessionLifetime    = 12 * time.Hour
	maxFailures        = 5
	lockoutDuration    = time.Minute
	maxFamilySessions  = 128
	familyChatLimit    = 30
	familyChatWindow   = time.Minute
	familyPendingLimit = 20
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
	userID  string
	expires time.Time
}

// familyAuth is intentionally separate from the admin password and admin cookie.
// It keeps identity in server-side sessions and never accepts a user ID as authorization.
type familyAuth struct {
	passwords   map[string][sha256.Size]byte
	now         func() time.Time
	mu          sync.Mutex
	sessions    map[string]familyPrincipal
	chats       map[string][]time.Time
	pending     map[string]int
	failures    int
	lockedUntil time.Time
}

func newFamilyAuth(users []FamilyIdentity) (*familyAuth, error) {
	passwords := make(map[string][sha256.Size]byte, len(users))
	ids := make(map[string]bool, len(users))
	usedPasswords := make(map[[sha256.Size]byte]bool, len(users))
	for _, user := range users {
		sum := sha256.Sum256([]byte(user.Password))
		if len(user.ID) < 1 || len(user.ID) > 128 || strings.TrimSpace(user.ID) != user.ID ||
			strings.ContainsAny(user.ID, "\r\n") || len(user.Password) < MinPasswordLength ||
			ids[user.ID] || usedPasswords[sum] {
			return nil, fmt.Errorf("invalid family identity")
		}
		ids[user.ID] = true
		usedPasswords[sum] = true
		passwords[user.ID] = sum
	}
	return &familyAuth{passwords: passwords, now: time.Now, sessions: map[string]familyPrincipal{}, chats: map[string][]time.Time{}, pending: map[string]int{}}, nil
}

func (a *familyAuth) login(userID, password string) (int, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if now.Before(a.lockedUntil) {
		return http.StatusTooManyRequests, ""
	}
	sum, ok := a.passwords[userID]
	passwordSum := sha256.Sum256([]byte(password))
	if !ok || subtle.ConstantTimeCompare(sum[:], passwordSum[:]) != 1 {
		a.failures++
		if a.failures >= maxFailures {
			a.failures, a.lockedUntil = 0, now.Add(lockoutDuration)
		}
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
	a.failures = 0
	a.sessions[token] = familyPrincipal{userID: userID, expires: now.Add(sessionLifetime)}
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
	return principal, ok
}

func (a *familyAuth) startChat(userID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending[userID] >= familyPendingLimit {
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
	return true
}

func (a *familyAuth) finishChat(userID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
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
