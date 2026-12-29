package chat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"strings"

	"github.com/tmeazell1/marmalade/internal/tools"
)

type Web struct {
	session Session
	host    string
	token   string
	page    *template.Template
	auth    *auth
}

// NewWeb only accepts a loopback listener address, with the exact host checked on requests.
// Chat requires signing in with password.
func NewWeb(session Session, addr net.Addr, password string) (*Web, error) {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil || host != "127.0.0.1" || port == "" || session == nil {
		return nil, fmt.Errorf("web chat requires an IPv4 loopback listener and session")
	}
	if len(password) < MinPasswordLength {
		return nil, fmt.Errorf("web chat password must be at least %d characters", MinPasswordLength)
	}
	token, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("could not initialize web protection")
	}
	page, err := template.New("pages").Parse(webPage + loginPage + pageStyle)
	if err != nil {
		return nil, fmt.Errorf("could not initialize web page: %w", err)
	}
	return &Web{session: session, host: addr.String(), token: token, page: page, auth: newAuth(password)}, nil
}

func (w *Web) ServeHTTP(out http.ResponseWriter, req *http.Request) {
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || req.Host != w.host {
		http.Error(out, "Forbidden", http.StatusForbidden)
		return
	}
	out.Header().Set("Cache-Control", "no-store")
	out.Header().Set("X-Content-Type-Options", "nosniff")
	out.Header().Set("Referrer-Policy", "no-referrer")
	out.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+w.token+"'; style-src 'nonce-"+w.token+"'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	if req.Method == http.MethodGet && req.URL.Path == "/" {
		name := "login"
		if w.auth.valid(req) {
			name = "chat"
		}
		var page bytes.Buffer
		if err := w.page.ExecuteTemplate(&page, name, w.token); err != nil {
			http.Error(out, "Could not render chat", http.StatusInternalServerError)
			return
		}
		out.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := out.Write(page.Bytes()); err != nil {
			log.Print("failed to write chat page")
		}
		return
	}
	if req.Method != http.MethodPost || req.Header.Get("Origin") != "http://"+w.host || req.Header.Get("X-Marmalade-Token") != w.token || req.Header.Get("Content-Type") != "application/json" {
		http.Error(out, "Forbidden", http.StatusForbidden)
		return
	}
	if req.URL.Path == "/api/login" {
		w.handleLogin(out, req)
		return
	}
	if !w.auth.valid(req) {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	switch req.URL.Path {
	case "/api/chat":
		w.handleChat(out, req)
	case "/api/reset":
		if err := w.session.Reset(req.Context()); err != nil {
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "could not clear conversation"})
			return
		}
		writeJSON(out, http.StatusOK, map[string]string{"status": "cleared"})
	case "/api/logout":
		w.auth.logout(req)
		http.SetCookie(out, newCookie("", -1))
		writeJSON(out, http.StatusOK, map[string]string{"status": "signed out"})
	default:
		http.NotFound(out, req)
	}
}

// decodeBody reads a single bounded JSON object with no unknown fields.
func decodeBody(out http.ResponseWriter, req *http.Request, value any) bool {
	d := json.NewDecoder(http.MaxBytesReader(out, req.Body, 8192))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil || d.Decode(&struct{}{}) != io.EOF {
		writeJSON(out, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return false
	}
	return true
}

func (w *Web) handleLogin(out http.ResponseWriter, req *http.Request) {
	var input struct {
		Password string `json:"password"`
	}
	if !decodeBody(out, req, &input) {
		return
	}
	status, token := w.auth.login(input.Password)
	switch status {
	case http.StatusOK:
		http.SetCookie(out, newCookie(token, int(sessionLifetime.Seconds())))
		writeJSON(out, status, map[string]string{"status": "signed in"})
	case http.StatusTooManyRequests:
		writeJSON(out, status, map[string]string{"error": "too many attempts; wait a minute"})
	case http.StatusUnauthorized:
		writeJSON(out, status, map[string]string{"error": "incorrect password"})
	default:
		writeJSON(out, status, map[string]string{"error": "could not sign in"})
	}
}

func (w *Web) handleChat(out http.ResponseWriter, req *http.Request) {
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
	answer, traces, err := w.session.AskWithTrace(req.Context(), tools.Admin, input.Message)
	if err != nil {
		writeJSON(out, http.StatusBadGateway, map[string]any{"error": err.Error(), "tools": traces, "answer": answer})
		return
	}
	writeJSON(out, http.StatusOK, map[string]any{"answer": answer, "tools": traces})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Print("failed to write chat response")
	}
}

const pageStyle = `{{define "style"}}<style nonce="{{.}}">
body{font-family:system-ui,sans-serif;max-width:48rem;margin:2rem auto;padding:0 1rem;background:#fffaf2;color:#29221b}
main{min-height:45vh} .entry{white-space:pre-wrap;overflow-wrap:anywhere;border-bottom:1px solid #ddd;padding:.7rem 0}
textarea,input{box-sizing:border-box;width:100%;font:inherit;padding:.4rem}textarea{min-height:5rem}button{font:inherit;padding:.5rem 1rem;margin:.5rem .5rem 0 0}
</style>{{end}}`

const loginPage = `{{define "login"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Marmalade sign in</title>{{template "style" .}}</head><body><h1>Marmalade</h1>
<p><label for="password">Admin password</label></p>
<input id="password" type="password" autocomplete="current-password" maxlength="1024">
<div><button id="signin">Sign in</button></div><p id="status" role="alert"></p>
<script nonce="{{.}}">
const token={{.}},password=document.getElementById("password"),signin=document.getElementById("signin"),statusLine=document.getElementById("status");
async function login(){signin.disabled=true;statusLine.textContent="";try{const r=await fetch("/api/login",{method:"POST",headers:{"Content-Type":"application/json","X-Marmalade-Token":token},body:JSON.stringify({password:password.value})});if(r.ok){location.reload();return}const d=await r.json().catch(()=>({}));statusLine.textContent=d.error||"Sign in failed; reload the page and try again."}finally{signin.disabled=false}}
signin.onclick=login;password.onkeydown=e=>{if(e.key==="Enter")login()};password.focus();
</script></body></html>{{end}}`

const webPage = `{{define "chat"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Marmalade chat</title>{{template "style" .}}</head><body><h1>Marmalade</h1><p>Read-only admin chat. Selected service data is sent to OpenAI; chat history is stored locally for a limited time.</p>
<main id="messages" aria-live="polite"></main><textarea id="input" maxlength="4096" aria-label="Message"></textarea>
<div><button id="send">Send</button><button id="clear">New conversation</button><button id="logout">Sign out</button></div>
<script nonce="{{.}}">
const token={{.}},messages=document.getElementById("messages"),input=document.getElementById("input"),send=document.getElementById("send"),clear=document.getElementById("clear"),logout=document.getElementById("logout");
function add(who,text){const p=document.createElement("div");p.className="entry";p.textContent=who+": "+text;messages.appendChild(p)}
async function post(path,data){const r=await fetch(path,{method:"POST",headers:{"Content-Type":"application/json","X-Marmalade-Token":token},body:JSON.stringify(data)});if(r.status===401){location.reload();throw new Error("Sign in required")}const d=await r.json();if(!r.ok)throw Object.assign(new Error(d.error||"Request failed"),{tools:d.tools,answer:d.answer});return d}
function showTools(tools){for(const t of tools||[])add("Tool",t.name+(t.source?" ("+t.source+")":"")+": "+t.status+" ("+t.duration_ms+" ms)")}
send.onclick=async()=>{const text=input.value.trim();if(!text)return;input.value="";add("You",text);send.disabled=true;clear.disabled=true;try{const d=await post("/api/chat",{message:text});showTools(d.tools);add("Marmalade",d.answer)}catch(e){showTools(e.tools);if(e.answer)add("Marmalade",e.answer);add("Error",e.message)}finally{send.disabled=false;clear.disabled=false}};
clear.onclick=async()=>{clear.disabled=true;send.disabled=true;try{await post("/api/reset",{});messages.replaceChildren()}catch(e){add("Error",e.message)}finally{clear.disabled=false;send.disabled=false}};
logout.onclick=async()=>{try{await post("/api/logout",{});location.reload()}catch(e){add("Error",e.message)}};
</script></body></html>{{end}}`
