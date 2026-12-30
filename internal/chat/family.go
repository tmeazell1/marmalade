package chat

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type FamilyHistoryStore interface {
	SaveFamilyExchange(ctx context.Context, userID, conversation, question, answer, tools string, now time.Time) error
	DeleteFamilyConversation(ctx context.Context, userID, conversation string) error
	PurgeFamilyHistory(ctx context.Context, now time.Time, days int) error
}

type familySessionEntry struct {
	mu           sync.Mutex
	userID       string
	conversation string
	session      Session
	expires      time.Time
}

type FamilyWeb struct {
	host    string
	token   string
	page    *template.Template
	auth    *familyAuth
	factory func(userID string) Session
	store   FamilyHistoryStore
	redact  func(string) string
	days    int

	mu       sync.Mutex
	sessions map[string]*familySessionEntry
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

func newFamilyWeb(addr net.Addr, users []FamilyIdentity, factory func(string) Session, store FamilyHistoryStore, redact func(string) string, days int) (*FamilyWeb, error) {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil || host != "127.0.0.1" || port == "" {
		return nil, fmt.Errorf("family web chat requires an IPv4 loopback listener")
	}
	if factory == nil || redact == nil || len(users) == 0 || len(users) > 256 || days < 0 || (store == nil && days != 0) {
		return nil, fmt.Errorf("family web chat requires identities and isolated session storage")
	}
	auth, err := newFamilyAuth(users)
	if err != nil {
		return nil, err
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
		sessions: map[string]*familySessionEntry{},
	}, nil
}

func (w *FamilyWeb) ServeHTTP(out http.ResponseWriter, req *http.Request) {
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || req.Host != w.host {
		http.Error(out, "Forbidden", http.StatusForbidden)
		return
	}
	out.Header().Set("Cache-Control", "no-store")
	out.Header().Set("X-Content-Type-Options", "nosniff")
	out.Header().Set("Referrer-Policy", "no-referrer")
	out.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+w.token+"'; style-src 'nonce-"+w.token+"'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	if req.Method == http.MethodGet && req.URL.Path == "/family" {
		name := "family-login"
		if _, ok := w.auth.principal(req); ok {
			name = "family-chat"
		}
		var page bytes.Buffer
		if err := w.page.ExecuteTemplate(&page, name, w.token); err != nil {
			http.Error(out, "Could not render family chat", http.StatusInternalServerError)
			return
		}
		out.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := out.Write(page.Bytes()); err != nil {
			log.Print("failed to write family chat page")
		}
		return
	}
	if req.Method != http.MethodPost || req.Header.Get("Origin") != "http://"+w.host ||
		req.Header.Get("X-Marmalade-Token") != w.token ||
		req.Header.Get("Content-Type") != "application/json" {
		http.Error(out, "Forbidden", http.StatusForbidden)
		return
	}
	if req.URL.Path == "/family/api/login" {
		w.handleLogin(out, req)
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
	switch req.URL.Path {
	case "/family/api/chat":
		w.handleChat(out, req, cookie.Value, principal)
	case "/family/api/reset":
		w.handleReset(out, req, cookie.Value, principal)
	case "/family/api/logout":
		w.handleLogout(out, req, cookie.Value, principal)
	default:
		http.NotFound(out, req)
	}
}

func (w *FamilyWeb) handleLogin(out http.ResponseWriter, req *http.Request) {
	var input struct {
		UserID   string `json:"user_id"`
		Password string `json:"password"`
	}
	if !decodeBody(out, req, &input) {
		return
	}
	status, token := w.auth.login(input.UserID, input.Password)
	if status != http.StatusOK {
		if status == http.StatusTooManyRequests {
			writeJSON(out, status, map[string]string{"error": "too many attempts or active sessions; try again later"})
		} else if status == http.StatusUnauthorized {
			writeJSON(out, status, map[string]string{"error": "incorrect sign-in"})
		} else {
			writeJSON(out, status, map[string]string{"error": "could not sign in"})
		}
		return
	}
	conversation, err := randomToken()
	if err != nil {
		w.auth.revokeToken(token)
		writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "could not start chat"})
		return
	}
	principal, ok := w.auth.principalToken(token)
	session := w.factory(input.UserID)
	if !ok || session == nil {
		w.auth.revokeToken(token)
		writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "could not start chat"})
		return
	}
	w.mu.Lock()
	now := w.auth.now()
	for key, entry := range w.sessions {
		if !now.Before(entry.expires) {
			delete(w.sessions, key)
		}
	}
	w.sessions[token] = &familySessionEntry{
		userID: principal.userID, conversation: conversation, session: session, expires: principal.expires,
	}
	w.mu.Unlock()
	http.SetCookie(out, newFamilyCookie(token, int(sessionLifetime.Seconds())))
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
		writeJSON(out, http.StatusBadRequest, map[string]string{"error": "message must be between 1 and 4096 bytes"})
		return
	}
	w.mu.Lock()
	entry, ok := w.sessions[token]
	w.mu.Unlock()
	if !ok || entry.userID != principal.userID {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	if !w.auth.startChat(principal.userID) {
		writeJSON(out, http.StatusTooManyRequests, map[string]string{"error": "too many requests; wait a minute"})
		return
	}
	defer w.auth.finishChat(principal.userID)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	current, ok := w.auth.principalToken(token)
	if !ok || current.userID != principal.userID || entry.userID != current.userID {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	ctx := tools.WithFamilyUser(req.Context(), current.userID)
	answer, _, err := entry.session.AskWithTrace(ctx, tools.Family, input.Message)
	if err != nil {
		writeJSON(out, http.StatusBadGateway, map[string]string{"error": "the family request could not be completed"})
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
			writeJSON(out, http.StatusBadGateway, map[string]string{"error": "the family response could not be saved"})
			return
		}
	}
	writeJSON(out, http.StatusOK, map[string]string{"answer": w.redactText(answer)})
}

func (w *FamilyWeb) handleReset(out http.ResponseWriter, req *http.Request, token string, principal familyPrincipal) {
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
		writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "conversation could not be restarted"})
		return
	}
	if err := entry.session.Reset(req.Context()); err != nil {
		writeJSON(out, http.StatusBadGateway, map[string]string{"error": "conversation could not be cleared"})
		return
	}
	if w.store != nil {
		if err := w.store.DeleteFamilyConversation(req.Context(), entry.userID, entry.conversation); err != nil {
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "conversation could not be deleted"})
			return
		}
	}
	entry.conversation = conversation
	writeJSON(out, http.StatusOK, map[string]string{"status": "cleared"})
}

func (w *FamilyWeb) handleLogout(out http.ResponseWriter, _ *http.Request, token string, principal familyPrincipal) {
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
	w.mu.Unlock()
	http.SetCookie(out, newFamilyCookie("", -1))
	writeJSON(out, http.StatusOK, map[string]string{"status": "signed out"})
}

func (w *FamilyWeb) redactText(text string) string {
	if w.redact == nil {
		return text
	}
	return w.redact(text)
}

const familyPageStyle = `{{define "family-style"}}<style nonce="{{.}}">
body{font-family:system-ui,sans-serif;max-width:48rem;margin:2rem auto;padding:0 1rem;background:#fffaf2;color:#29221b}
main{min-height:45vh}.entry{white-space:pre-wrap;overflow-wrap:anywhere;border-bottom:1px solid #ddd;padding:.7rem 0}
textarea,input{box-sizing:border-box;width:100%;font:inherit;padding:.4rem}textarea{min-height:5rem}button{font:inherit;padding:.5rem 1rem;margin:.5rem .5rem 0 0}
</style>{{end}}`

const familyLoginPage = `{{define "family-login"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Marmalade family sign in</title>{{template "family-style" .}}</head><body><h1>Marmalade family</h1>
<p><label for="userid">Family name</label></p><input id="userid" autocomplete="username" maxlength="128">
<p><label for="password">Password</label></p><input id="password" type="password" autocomplete="current-password" maxlength="1024">
<div><button id="signin">Sign in</button></div><p id="status" role="alert"></p>
<script nonce="{{.}}">
const token={{.}},userid=document.getElementById("userid"),password=document.getElementById("password"),signin=document.getElementById("signin"),statusLine=document.getElementById("status");
async function login(){signin.disabled=true;statusLine.textContent="";try{const r=await fetch("/family/api/login",{method:"POST",headers:{"Content-Type":"application/json","X-Marmalade-Token":token},body:JSON.stringify({user_id:userid.value,password:password.value})});if(r.ok){location.reload();return}const d=await r.json().catch(()=>({}));statusLine.textContent=d.error||"Sign in failed"}finally{signin.disabled=false}}
signin.onclick=login;password.onkeydown=e=>{if(e.key==="Enter")login()};
</script></body></html>{{end}}`

const familyPage = `{{define "family-chat"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Marmalade family chat</title>{{template "family-style" .}}</head><body><h1>Marmalade family</h1>
<p>Read-only media questions. The curated catalog does not establish current availability. Media requests stay in Jellyseerr/Seerr.</p>
<main id="messages" aria-live="polite"></main><textarea id="input" maxlength="4096" aria-label="Message"></textarea>
<div><button id="send">Send</button><button id="clear">Delete conversation</button><button id="logout">Sign out</button></div>
<p id="status" role="status"></p>
<script nonce="{{.}}">
const token={{.}},messages=document.getElementById("messages"),input=document.getElementById("input"),send=document.getElementById("send"),clear=document.getElementById("clear"),logout=document.getElementById("logout"),statusLine=document.getElementById("status");
function add(who,text){const p=document.createElement("div");p.className="entry";p.textContent=who+": "+text;messages.appendChild(p)}
async function post(path,data){const r=await fetch(path,{method:"POST",headers:{"Content-Type":"application/json","X-Marmalade-Token":token},body:JSON.stringify(data)});if(r.status===401){location.reload();throw new Error("Sign in required")}const d=await r.json().catch(()=>({}));if(!r.ok)throw new Error(d.error||"Request failed");return d}
send.onclick=async()=>{const text=input.value.trim();if(!text)return;input.value="";add("You",text);send.disabled=true;clear.disabled=true;statusLine.textContent="";try{const d=await post("/family/api/chat",{message:text});add("Marmalade",d.answer)}catch(e){statusLine.textContent=e.message}finally{send.disabled=false;clear.disabled=false}};
clear.onclick=async()=>{clear.disabled=true;send.disabled=true;try{await post("/family/api/reset",{});messages.replaceChildren();statusLine.textContent="Conversation deleted"}catch(e){statusLine.textContent=e.message}finally{clear.disabled=false;send.disabled=false}};
logout.onclick=async()=>{try{await post("/family/api/logout",{});location.reload()}catch(e){statusLine.textContent=e.message}};
</script></body></html>{{end}}`
