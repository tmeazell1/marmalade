package chat

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"sync"
	"time"
)

const (
	MinPasswordLength = 12
	sessionCookie     = "marmalade_session"
	sessionLifetime   = 12 * time.Hour
	maxFailures       = 5
	lockoutDuration   = time.Minute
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

func newCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteStrictMode}
}
