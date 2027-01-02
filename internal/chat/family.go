package chat

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/store"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type FamilyHistoryStore interface {
	SaveFamilyExchange(ctx context.Context, userID, conversation, question, answer, tools string, now time.Time) error
	FamilyHistory(ctx context.Context, userID string) ([]store.FamilyExchange, error)
	DeleteFamilyHistory(ctx context.Context, userID string) error
	PurgeFamilyHistory(ctx context.Context, now time.Time, days int) error
}

type familyMessageStore interface {
	ConsumeHouseholdMessage(context.Context, store.HouseholdActionPrincipal, time.Time, int) (bool, error)
}

const (
	familyDailyMessageLimit = 100
	familyLoginCSRFLifetime = time.Hour
	familySignInFailed      = "Marmalade couldn't sign you in. Try again, or tell the owner."
	familyDeleteFailed      = "Couldn't delete the conversation. Try again, or tell the owner."
)

type familySessionEntry struct {
	mu           sync.Mutex
	userID       string
	conversation string
	session      Session
}

type FamilyWeb struct {
	host     string
	token    string
	page     *template.Template
	auth     *familyAuth
	factory  func(userID string) Session
	store    FamilyHistoryStore
	messages familyMessageStore
	series   *Web
	redact   func(string) string
	days     int

	accountMu    sync.Mutex
	accountLocks map[string]*sync.Mutex
	mu           sync.Mutex
	sessions     map[string]*familySessionEntry
	expires      map[string]time.Time
	started      bool
	proxied      bool
	origin       string
	publicHost   string
	basePath     string
	restore      bool
}

// ConfigureHTTPSProxy must be called before serving. Client identity continues
// to come from a valid Marmalade account session, never from proxy metadata.
func (w *FamilyWeb) ConfigureHTTPSProxy(origin, basePath string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		u.Host != strings.ToLower(u.Host) || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("a single HTTPS origin is required")
	}
	if basePath == "/" {
		basePath = ""
	}
	basePath = strings.TrimSuffix(basePath, "/")
	if basePath != "" && (!strings.HasPrefix(basePath, "/") || path.Clean(basePath) != basePath ||
		strings.ContainsAny(basePath, `%\?#`) || strings.IndexFunc(basePath, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/-._~", r))
	}) >= 0) {
		return fmt.Errorf("invalid HTTPS base path")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started || w.proxied {
		return fmt.Errorf("HTTPS proxy must be configured once before household chat starts")
	}
	w.proxied, w.publicHost, w.origin, w.basePath = true, u.Host, "https://"+u.Host, basePath
	return nil
}

// NewFamilyWeb creates fresh sessions using only an isolated family catalog agent.
func NewFamilyWeb(addr net.Addr, users []FamilyIdentity, familyAgent *agent.Agent, store FamilyHistoryStore, days int) (*FamilyWeb, error) {
	if !familyAgent.UsesFamilyCatalog() {
		return nil, fmt.Errorf("family web chat requires an isolated family catalog agent")
	}
	for _, user := range users {
		if !familyAgent.HasFamilyUser(user.ID) {
			return nil, fmt.Errorf("family web chat requires an explicit catalog for every identity")
		}
	}
	return newFamilyWeb(addr, users, func(string) Session { return familyAgent.NewSession() }, store, familyAgent.Redact, days)
}

// NewFamilyWebWithAccounts is a loopback-only, read-only prototype; it is not
// the household deployment and cannot be attached to the admin web handler.
func NewFamilyWebWithAccounts(addr net.Addr, accounts FamilyAccountSource, familyAgent *agent.Agent, history FamilyHistoryStore, days int) (*FamilyWeb, error) {
	if !familyAgent.UsesFamilyCatalog() {
		return nil, fmt.Errorf("family web chat requires an isolated family catalog agent")
	}
	messages, ok := accounts.(familyMessageStore)
	if !ok {
		return nil, fmt.Errorf("family web chat requires a daily message store")
	}
	auth, err := newStoredFamilyAuth(accounts)
	if err != nil {
		return nil, err
	}
	web, err := newFamilyWebWithAuth(addr, auth, func(userID string) Session {
		if !familyAgent.HasFamilyUser(userID) {
			return nil
		}
		return familyAgent.NewSession()
	}, history, familyAgent.Redact, days)
	if err != nil {
		return nil, err
	}
	web.messages = messages
	return web, nil
}

// NewFamilyWebWithHouseholdMedia is a loopback-only prototype, not a public deployment.
func NewFamilyWebWithHouseholdMedia(addr net.Addr, state *store.Store, familyAgent *agent.Agent, series *Web, days int) (*FamilyWeb, error) {
	if state == nil || series == nil || series.approvals != state || !familyAgent.UsesHouseholdMedia() ||
		series.sonarr == nil || series.redact == nil || series.seriesKey == "" {
		return nil, fmt.Errorf("household media chat requires matching account and series stores")
	}
	auth, err := newStoredFamilyAuth(state)
	if err != nil {
		return nil, err
	}
	web, err := newFamilyWebWithAuth(addr, auth, func(string) Session { return familyAgent.NewSession() }, state, familyAgent.Redact, days)
	if err != nil {
		return nil, err
	}
	web.series = series
	web.messages = state
	web.restore = true
	return web, nil
}

func newFamilyWeb(addr net.Addr, users []FamilyIdentity, factory func(string) Session, store FamilyHistoryStore, redact func(string) string, days int) (*FamilyWeb, error) {
	if len(users) == 0 || len(users) > 256 {
		return nil, fmt.Errorf("family web chat requires identities and isolated session storage")
	}
	auth, err := newFamilyAuth(users)
	if err != nil {
		return nil, err
	}
	return newFamilyWebWithAuth(addr, auth, factory, store, redact, days)
}

func newFamilyWebWithAuth(addr net.Addr, auth *familyAuth, factory func(string) Session, store FamilyHistoryStore, redact func(string) string, days int) (*FamilyWeb, error) {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil || host != "127.0.0.1" || port == "" {
		return nil, fmt.Errorf("family web chat requires an IPv4 loopback listener")
	}
	if auth == nil || factory == nil || redact == nil || days < 0 || (store == nil && days != 0) {
		return nil, fmt.Errorf("family web chat requires identities and isolated session storage")
	}
	token, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("could not initialize family web protection")
	}
	page, err := template.New("family").Parse(familyLoginPage + familyPage + familyPageStyle)
	if err != nil {
		return nil, fmt.Errorf("could not initialize family web page: %w", err)
	}
	if store != nil {
		if err := store.PurgeFamilyHistory(context.Background(), time.Now(), days); err != nil {
			return nil, fmt.Errorf("could not initialize family history: %w", err)
		}
	}
	return &FamilyWeb{
		host: addr.String(), token: token, page: page, auth: auth,
		factory: factory, store: store, redact: redact, days: days,
		accountLocks: map[string]*sync.Mutex{}, sessions: map[string]*familySessionEntry{}, expires: map[string]time.Time{},
	}, nil
}

func (w *FamilyWeb) lockAccount(userID string) func() {
	// Keep the lock across session expiry so a new login cannot race a reset.
	w.accountMu.Lock()
	lock := w.accountLocks[userID]
	if lock == nil {
		lock = &sync.Mutex{}
		w.accountLocks[userID] = lock
	}
	w.accountMu.Unlock()
	lock.Lock()
	return lock.Unlock
}

func (w *FamilyWeb) ServeHTTP(out http.ResponseWriter, req *http.Request) {
	w.mu.Lock()
	w.started = true
	proxied, expectedHost, origin, basePath := w.proxied, w.publicHost, w.origin, w.basePath
	w.mu.Unlock()
	if !proxied {
		expectedHost, origin = w.host, "http://"+w.host
	}
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	remoteIP := net.ParseIP(host)
	if err != nil || remoteIP == nil || !remoteIP.IsLoopback() || req.Host != expectedHost || req.URL.RawPath != "" {
		http.Error(out, "Forbidden", http.StatusForbidden)
		return
	}
	clientIP := remoteIP.String()
	if proxied {
		addresses := req.Header.Values("X-Marmalade-Client-IP")
		if len(addresses) != 1 || net.ParseIP(addresses[0]) == nil {
			http.Error(out, "Forbidden", http.StatusForbidden)
			return
		}
		clientIP = net.ParseIP(addresses[0]).String()
	}
	requestPath := req.URL.Path
	if basePath != "" {
		if !strings.HasPrefix(requestPath, basePath+"/") {
			http.NotFound(out, req)
			return
		}
		requestPath = strings.TrimPrefix(requestPath, basePath)
	}
	nonce, err := randomToken()
	if err != nil {
		http.Error(out, "Could not render family chat", http.StatusServiceUnavailable)
		return
	}
	out.Header().Set("Cache-Control", "no-store")
	out.Header().Set("X-Content-Type-Options", "nosniff")
	out.Header().Set("Referrer-Policy", "no-referrer")
	out.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	if proxied && req.Method == http.MethodGet && requestPath == "/" {
		http.Redirect(out, req, basePath+"/family", http.StatusSeeOther)
		return
	}
	if req.Method == http.MethodGet && requestPath == "/family" {
		name := "family-login"
		csrfToken := ""
		if principal, ok := w.auth.principal(req); ok {
			name = "family-chat"
			cookie, err := req.Cookie(familyCookie)
			if err != nil {
				writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
				return
			}
			if current, valid := w.auth.principalToken(cookie.Value); valid && current.userID == principal.userID {
				csrfToken = w.sessionCSRF(cookie.Value)
			} else {
				writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
				return
			}
		} else {
			csrfToken = w.newLoginCSRF()
		}
		var page bytes.Buffer
		if err := w.page.ExecuteTemplate(&page, name, struct {
			Token          string
			CSRF           string
			HouseholdMedia bool
			AllowAdd       bool
			BasePath       string
			RestoreHistory bool
		}{nonce, csrfToken, w.series != nil, w.series != nil && w.series.seriesAddsOpen(req.Context()), basePath, w.restore && w.days != 0}); err != nil {
			http.Error(out, "Could not render family chat", http.StatusInternalServerError)
			return
		}
		out.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := out.Write(page.Bytes()); err != nil {
			log.Print("failed to write family chat page")
		}
		return
	}
	if requestPath == "/family/api/login" {
		if req.Method != http.MethodPost || req.Header.Get("Origin") != origin ||
			req.Header.Get("Content-Type") != "application/json" ||
			!w.validLoginCSRF(req.Header.Get("X-Marmalade-Token")) {
			http.Error(out, "Forbidden", http.StatusForbidden)
			return
		}
		w.handleLogin(out, req, clientIP)
		return
	}
	if !familySensitivePath(requestPath) {
		http.NotFound(out, req)
		return
	}
	principal, ok := w.auth.principal(req)
	if !ok {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	cookie, err := req.Cookie(familyCookie)
	if err != nil {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	if req.Method != http.MethodPost || req.Header.Get("Origin") != origin ||
		req.Header.Get("Content-Type") != "application/json" ||
		subtle.ConstantTimeCompare([]byte(req.Header.Get("X-Marmalade-Token")), []byte(w.sessionCSRF(cookie.Value))) != 1 {
		http.Error(out, "Forbidden", http.StatusForbidden)
		return
	}
	switch requestPath {
	case "/family/api/history":
		w.handleHistory(out, req, cookie.Value, principal)
	case "/family/api/chat":
		w.handleChat(out, req, cookie.Value, principal)
	case "/family/api/series-confirm":
		if w.series == nil {
			http.NotFound(out, req)
			return
		}
		if !w.series.defaultSeriesAdds {
			writeJSON(out, http.StatusForbidden, map[string]string{"error": "Series additions are paused, so nothing was added.", "code": "not_added"})
			return
		}
		w.handleSeriesConfirm(out, req, cookie.Value, principal)
	case "/family/api/reset":
		w.handleReset(out, req, cookie.Value, principal)
	case "/family/api/logout":
		w.handleLogout(out, req, cookie.Value, principal)
	default:
		http.NotFound(out, req)
	}
}

func familySensitivePath(requestPath string) bool {
	switch requestPath {
	case "/family/api/history", "/family/api/chat", "/family/api/series-confirm",
		"/family/api/reset", "/family/api/logout":
		return true
	default:
		return false
	}
}

// Login tokens are signed rather than stored, so a mistyped password can be
// retried and strangers loading the page cannot push out a family member's token.
func (w *FamilyWeb) newLoginCSRF() string {
	expires := strconv.FormatInt(w.auth.now().Add(familyLoginCSRFLifetime).Unix(), 10)
	return expires + "." + w.csrfMAC("family-login-csrf", expires)
}

func (w *FamilyWeb) validLoginCSRF(token string) bool {
	expires, mac, ok := strings.Cut(token, ".")
	if !ok || !hmac.Equal([]byte(mac), []byte(w.csrfMAC("family-login-csrf", expires))) {
		return false
	}
	unix, err := strconv.ParseInt(expires, 10, 64)
	return err == nil && w.auth.now().Before(time.Unix(unix, 0))
}

func (w *FamilyWeb) sessionCSRF(sessionToken string) string {
	return w.csrfMAC("family-csrf", sessionToken)
}

func (w *FamilyWeb) csrfMAC(purpose, value string) string {
	mac := hmac.New(sha256.New, []byte(w.token))
	_, _ = mac.Write([]byte(purpose + "\x00" + value))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (w *FamilyWeb) handleHistory(out http.ResponseWriter, req *http.Request, token string, principal familyPrincipal) {
	var input struct{}
	if !decodeBody(out, req, &input) {
		return
	}
	unlock := w.lockAccount(principal.userID)
	defer unlock()
	w.mu.Lock()
	entry, ok := w.sessions[token]
	w.mu.Unlock()
	if !ok {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	current, ok := w.auth.principalToken(token)
	if !ok || current.userID != principal.userID || entry.userID != current.userID {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	history := []store.FamilyExchange{}
	if w.store != nil && w.days != 0 {
		var err error
		history, err = w.store.FamilyHistory(req.Context(), current.userID)
		if err != nil {
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "Couldn't load your earlier messages. Reload the page."})
			return
		}
	}
	if _, ok := w.auth.principalToken(token); !ok {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	writeJSON(out, http.StatusOK, map[string]any{"history": history})
}

func (w *FamilyWeb) handleLogin(out http.ResponseWriter, req *http.Request, clientIP string) {
	var input struct {
		UserID   string `json:"user_id"`
		Password string `json:"password"`
	}
	if !decodeBody(out, req, &input) {
		return
	}
	status, token := w.auth.loginFrom(input.UserID, input.Password, clientIP)
	if status != http.StatusOK {
		if status == http.StatusTooManyRequests {
			writeJSON(out, status, map[string]string{"error": "Too many sign-in attempts. Wait a few minutes and try again."})
		} else if status == http.StatusUnauthorized {
			writeJSON(out, status, map[string]string{"error": "That name or password didn't match."})
		} else {
			writeJSON(out, status, map[string]string{"error": familySignInFailed})
		}
		return
	}
	conversation, err := randomToken()
	if err != nil {
		w.auth.revokeToken(token)
		writeJSON(out, http.StatusInternalServerError, map[string]string{"error": familySignInFailed})
		return
	}
	principal, ok := w.auth.principalToken(token)
	if !ok {
		w.auth.revokeToken(token)
		writeJSON(out, http.StatusInternalServerError, map[string]string{"error": familySignInFailed})
		return
	}
	unlock := w.lockAccount(principal.userID)
	defer unlock()
	w.mu.Lock()
	now := w.auth.now()
	var entry *familySessionEntry
	for key, existing := range w.sessions {
		if !now.Before(w.expires[key]) {
			delete(w.sessions, key)
			delete(w.expires, key)
		} else if existing.userID == principal.userID {
			if _, valid := w.auth.principalToken(key); valid {
				entry = existing
			} else {
				delete(w.sessions, key)
				delete(w.expires, key)
			}
		}
	}
	if entry == nil {
		session := w.factory(principal.userID)
		if session == nil {
			w.mu.Unlock()
			w.auth.revokeToken(token)
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": familySignInFailed})
			return
		}
		if w.restore && w.store != nil && w.days != 0 {
			restorer, ok := session.(interface {
				RestoreHistory(context.Context, []agent.Exchange) error
			})
			if !ok {
				w.mu.Unlock()
				w.auth.revokeToken(token)
				writeJSON(out, http.StatusInternalServerError, map[string]string{"error": familySignInFailed})
				return
			}
			if err := w.store.PurgeFamilyHistory(req.Context(), w.auth.now(), w.days); err != nil {
				w.mu.Unlock()
				w.auth.revokeToken(token)
				writeJSON(out, http.StatusInternalServerError, map[string]string{"error": familySignInFailed})
				return
			}
			history, err := w.store.FamilyHistory(req.Context(), principal.userID)
			if err != nil {
				w.mu.Unlock()
				w.auth.revokeToken(token)
				writeJSON(out, http.StatusInternalServerError, map[string]string{"error": familySignInFailed})
				return
			}
			exchanges := make([]agent.Exchange, 0, len(history))
			for _, exchange := range history {
				exchanges = append(exchanges, agent.Exchange{Question: exchange.Question, Answer: exchange.Answer})
			}
			if err := restorer.RestoreHistory(req.Context(), exchanges); err != nil {
				w.mu.Unlock()
				w.auth.revokeToken(token)
				writeJSON(out, http.StatusInternalServerError, map[string]string{"error": familySignInFailed})
				return
			}
		}
		entry = &familySessionEntry{userID: principal.userID, conversation: conversation, session: session}
	}
	if current, valid := w.auth.principalToken(token); !valid || current.userID != principal.userID {
		w.mu.Unlock()
		w.auth.revokeToken(token)
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	w.sessions[token] = entry
	w.expires[token] = principal.expires
	w.mu.Unlock()
	http.SetCookie(out, w.familyCookie(token, int(sessionLifetime.Seconds())))
	writeJSON(out, http.StatusOK, map[string]string{"status": "signed in"})
}

func (w *FamilyWeb) handleChat(out http.ResponseWriter, req *http.Request, token string, principal familyPrincipal) {
	var input struct {
		Message string `json:"message"`
	}
	if !decodeBody(out, req, &input) {
		return
	}
	if strings.TrimSpace(input.Message) == "" || len(input.Message) > 4096 {
		writeJSON(out, http.StatusBadRequest, map[string]string{"error": "That message is empty or too long. Please shorten it."})
		return
	}
	if !w.auth.startChat(principal.userID) {
		writeJSON(out, http.StatusTooManyRequests, map[string]string{"error": "Marmalade is busy. Wait a minute and try again."})
		return
	}
	defer w.auth.finishChat(principal.userID)
	unlock := w.lockAccount(principal.userID)
	defer unlock()
	w.mu.Lock()
	entry, ok := w.sessions[token]
	w.mu.Unlock()
	if !ok || entry.userID != principal.userID {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	current, ok := w.auth.principalToken(token)
	if !ok || current.userID != principal.userID || entry.userID != current.userID {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	if w.messages != nil {
		allowed, err := w.messages.ConsumeHouseholdMessage(req.Context(), store.HouseholdActionPrincipal{
			Name: current.userID, CredentialVersion: current.credentialVersion,
		}, w.auth.now(), familyDailyMessageLimit)
		if errors.Is(err, store.ErrHouseholdSessionInvalid) {
			writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
			return
		}
		if err != nil {
			log.Print("family message limit check failed")
			writeJSON(out, http.StatusServiceUnavailable, map[string]string{"error": "Could not check the message limit. Try again later."})
			return
		}
		if !allowed {
			writeJSON(out, http.StatusTooManyRequests, map[string]string{"error": "You've reached the daily message limit. It resets at midnight UTC."})
			return
		}
	}
	ctx := tools.WithFamilyUser(req.Context(), current.userID)
	var turn *householdSeriesTurn
	if w.series != nil && w.series.defaultSeriesAdds {
		var err error
		ctx, turn, err = w.series.householdTurn(req.Context(), w.auth, token)
		if err != nil {
			writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
			return
		}
	}
	answer, _, err := entry.session.AskWithTrace(ctx, tools.Family, input.Message)
	if err != nil && turn != nil && turn.alreadyManaged {
		answer, err = "This series is already in Sonarr.", nil
	} else if err != nil && turn != nil && turn.paused {
		answer, err = "Series additions are paused. Ask the owner for help.", nil
	} else if err != nil && turn != nil && turn.blockedReason != "" {
		answer, err = turn.blockedReason, nil
	}
	if err != nil {
		if errors.Is(err, agent.ErrBudgetLimit) {
			writeJSON(out, http.StatusServiceUnavailable, map[string]string{"error": "There isn't enough of this month's chat budget left for another request. Ask the owner for help."})
		} else {
			writeJSON(out, http.StatusBadGateway, map[string]string{"error": "Chat could not complete that request. Try again later or ask the owner for help."})
		}
		return
	}
	if _, ok := w.auth.principalToken(token); !ok {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	if w.store != nil && w.days != 0 {
		safeAnswer := w.redactText(answer)
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), 15*time.Second)
		defer cancel()
		saveErr := w.store.SaveFamilyExchange(saveCtx, entry.userID, entry.conversation,
			w.redactText(input.Message), safeAnswer, "[]", time.Now())
		if saveErr == nil {
			saveErr = w.store.PurgeFamilyHistory(saveCtx, time.Now(), w.days)
		}
		if saveErr != nil {
			writeJSON(out, http.StatusBadGateway, map[string]string{"error": "Marmalade couldn't save that answer. Try again, or tell the owner."})
			return
		}
	}
	response := map[string]any{"answer": w.redactText(answer)}
	if turn != nil && turn.proposal != nil {
		response["confirmation"] = map[string]any{
			"proposal_id": turn.proposal.ProposalID,
			"title":       turn.proposal.Preview.Title,
			"year":        turn.proposal.Preview.Year,
		}
	}
	writeJSON(out, http.StatusOK, response)
}

func (w *FamilyWeb) handleSeriesConfirm(out http.ResponseWriter, req *http.Request, token string, principal familyPrincipal) {
	unlock := w.lockAccount(principal.userID)
	defer unlock()
	w.mu.Lock()
	entry, ok := w.sessions[token]
	w.mu.Unlock()
	if !ok {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	current, ok := w.auth.principalToken(token)
	if !ok || current.userID != principal.userID || entry.userID != current.userID {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	w.series.handleHouseholdSeriesConfirm(out, req, w.auth, token)
}

func (w *FamilyWeb) handleReset(out http.ResponseWriter, req *http.Request, token string, principal familyPrincipal) {
	unlock := w.lockAccount(principal.userID)
	defer unlock()
	w.mu.Lock()
	entry, ok := w.sessions[token]
	w.mu.Unlock()
	if !ok {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	current, ok := w.auth.principalToken(token)
	if !ok || current.userID != principal.userID || entry.userID != current.userID {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	conversation, err := randomToken()
	if err != nil {
		writeJSON(out, http.StatusInternalServerError, map[string]string{"error": familyDeleteFailed})
		return
	}
	if err := entry.session.Reset(req.Context()); err != nil {
		writeJSON(out, http.StatusBadGateway, map[string]string{"error": familyDeleteFailed})
		return
	}
	if w.store != nil {
		if err := w.store.DeleteFamilyHistory(req.Context(), entry.userID); err != nil {
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": familyDeleteFailed})
			return
		}
	}
	entry.conversation = conversation
	writeJSON(out, http.StatusOK, map[string]string{"status": "cleared"})
}

func (w *FamilyWeb) handleLogout(out http.ResponseWriter, _ *http.Request, token string, principal familyPrincipal) {
	unlock := w.lockAccount(principal.userID)
	defer unlock()
	w.mu.Lock()
	entry, ok := w.sessions[token]
	w.mu.Unlock()
	if !ok {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	current, ok := w.auth.principalToken(token)
	if !ok || current.userID != principal.userID || entry.userID != current.userID {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	w.auth.revokeToken(token)
	w.mu.Lock()
	delete(w.sessions, token)
	delete(w.expires, token)
	w.mu.Unlock()
	http.SetCookie(out, w.familyCookie("", -1))
	writeJSON(out, http.StatusOK, map[string]string{"status": "signed out"})
}

func (w *FamilyWeb) redactText(text string) string {
	if w.redact == nil {
		return text
	}
	return w.redact(text)
}

func (w *FamilyWeb) familyCookie(value string, maxAge int) *http.Cookie {
	cookie := newFamilyCookie(value, maxAge)
	if w.proxied {
		cookie.Secure = true
		cookie.Path = w.basePath + "/family"
	}
	return cookie
}

const familyPageStyle = `{{define "family-style"}}<style nonce="{{.Token}}">
body{font-family:system-ui,sans-serif;max-width:48rem;margin:2rem auto;padding:0 1rem;background:#fffaf2;color:#29221b}
main{min-height:45vh}.entry{white-space:pre-wrap;overflow-wrap:anywhere;border-bottom:1px solid #ddd;padding:.7rem 0}
textarea,input{box-sizing:border-box;width:100%;min-height:44px;font:inherit;font-size:16px;padding:.4rem}textarea{min-height:5rem}
button{font:inherit;min-height:44px;padding:.5rem 1rem;margin:.5rem .5rem 0 0}
.confirmation{margin:1rem 0;padding:1rem;border:2px solid #79502b;border-radius:.5rem;background:#fff}
</style>{{end}}`

const familyLoginPage = `{{define "family-login"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Marmalade family sign in</title>{{template "family-style" .}}</head><body><h1>Marmalade family</h1>
<form id="form" method="post">
<p><label for="userid">Family name</label></p><input id="userid" name="username" autocomplete="username" autocapitalize="none" autocorrect="off" spellcheck="false" maxlength="128" required>
<p><label for="password">Password</label></p><input id="password" name="password" type="password" autocomplete="current-password" maxlength="1024" required>
<div><button id="signin" type="submit">Sign in</button></div></form><p id="status" role="alert"></p>
<script nonce="{{.Token}}">
const csrf={{.CSRF}},base={{.BasePath}},form=document.getElementById("form"),userid=document.getElementById("userid"),password=document.getElementById("password"),signin=document.getElementById("signin"),statusLine=document.getElementById("status");
async function login(){signin.disabled=true;statusLine.textContent="";try{const r=await fetch(base+"/family/api/login",{method:"POST",headers:{"Content-Type":"application/json","X-Marmalade-Token":csrf},body:JSON.stringify({user_id:userid.value.trim(),password:password.value.trim()})});if(r.ok){location.reload();return}if(r.status===403){statusLine.textContent="This page expired. Reloading...";setTimeout(()=>location.reload(),1500);return}const d=await r.json().catch(()=>({}));statusLine.textContent=d.error||"Sign in failed"}catch(e){statusLine.textContent="Could not connect. Try again later."}finally{signin.disabled=false}}
form.onsubmit=e=>{e.preventDefault();login()};
</script></body></html>{{end}}`

const familyPage = `{{define "family-chat"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Marmalade family chat</title>{{template "family-style" .}}</head><body><h1>Marmalade family</h1>
{{if .AllowAdd}}<p>Ask a media question, or ask to add a series (for example "add the series Jury Duty"). Nothing is added until you confirm.</p>{{else if .HouseholdMedia}}<p>Ask a media question. Series additions are paused.</p>{{else}}<p>Read-only media questions. The curated catalog does not establish current availability. Media requests stay in Jellyseerr/Seerr.</p>{{end}}
{{if .RestoreHistory}}<p>Your recent chats are saved, and the owner can read them. Marmalade remembers your last few questions.</p>{{else}}<p>Marmalade may not remember earlier questions after you sign out or it restarts.</p>{{end}}
<main id="messages" aria-live="polite"></main><textarea id="input" maxlength="4096" aria-label="Message" placeholder="Ask about a show or movie"></textarea>
<div><button id="send">Send</button><button id="clear">Delete conversation</button><button id="logout">Sign out</button></div>
<p id="status" role="status"></p>
<script nonce="{{.Token}}">
const csrf={{.CSRF}},base={{.BasePath}},messages=document.getElementById("messages"),input=document.getElementById("input"),send=document.getElementById("send"),clear=document.getElementById("clear"),logout=document.getElementById("logout"),statusLine=document.getElementById("status");
function show(element){messages.appendChild(element);element.scrollIntoView({block:"nearest"})}
function add(who,text){const p=document.createElement("div");p.className="entry";p.textContent=who+": "+text;show(p)}
async function post(path,data){let r;try{r=await fetch(base+path,{method:"POST",headers:{"Content-Type":"application/json","X-Marmalade-Token":csrf},body:JSON.stringify(data)})}catch(e){throw new Error("Could not connect. Try again later.")}if(r.status===401&&path!=="/family/api/series-confirm"){location.reload();throw new Error("Sign in required")}const d=await r.json().catch(()=>({}));if(!r.ok){const error=new Error(d.error||"Something went wrong. Reload the page and try again.");error.code=d.code;throw error}return d}
function confirmation(c){const box=document.createElement("div"),label=document.createElement("p"),yes=document.createElement("button"),no=document.createElement("button");box.className="confirmation";box.setAttribute("role","group");box.setAttribute("aria-label","Confirm series addition");label.textContent="Add "+c.title+(c.year?" ("+c.year+")":"")+"?";yes.textContent="Confirm add";no.textContent="Cancel";box.append(label,yes,no);show(box);no.onclick=()=>box.remove();yes.onclick=async()=>{yes.disabled=true;no.disabled=true;statusLine.textContent="Adding...";try{const d=await post("/family/api/series-confirm",{proposal_id:c.proposal_id});box.remove();statusLine.textContent="";add("Marmalade",d.status==="accepted"?"Added. It may take a while to show up.":"It is not clear whether the series was added. Do not retry; ask the owner to check.")}catch(e){box.remove();statusLine.textContent=e.code==="not_added"||e.code==="series_already_exists"?e.message:"The result is unclear. Do not retry; ask the owner to check."}}}
send.disabled=true;clear.disabled=true;post("/family/api/history",{}).then(d=>{for(const exchange of d.history){add("You",exchange.question);add("Marmalade",exchange.answer)}}).catch(e=>{statusLine.textContent=e.message}).finally(()=>{send.disabled=false;clear.disabled=false});
send.onclick=async()=>{const text=input.value.trim();if(!text)return;input.value="";add("You",text);send.disabled=true;clear.disabled=true;statusLine.textContent="Marmalade is checking...";try{const d=await post("/family/api/chat",{message:text});statusLine.textContent="";add("Marmalade",d.answer);if(d.confirmation)confirmation(d.confirmation)}catch(e){statusLine.textContent=e.message;if(!input.value)input.value=text}finally{send.disabled=false;clear.disabled=false}};
clear.onclick=async()=>{if(!window.confirm("Delete your whole conversation? This can't be undone."))return;clear.disabled=true;send.disabled=true;try{await post("/family/api/reset",{});messages.replaceChildren();statusLine.textContent="Conversation deleted"}catch(e){statusLine.textContent=e.message}finally{clear.disabled=false;send.disabled=false}};
logout.onclick=async()=>{try{await post("/family/api/logout",{});location.reload()}catch(e){statusLine.textContent=e.message}};
</script></body></html>{{end}}`
