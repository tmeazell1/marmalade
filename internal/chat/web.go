package chat

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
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
}

// NewWeb only accepts a loopback listener address, with the exact host checked on requests.
func NewWeb(session Session, addr net.Addr) (*Web, error) {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil || host != "127.0.0.1" || port == "" || session == nil {
		return nil, fmt.Errorf("web chat requires an IPv4 loopback listener and session")
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return nil, fmt.Errorf("could not initialize web protection")
	}
	page, err := template.New("chat").Parse(webPage)
	if err != nil {
		return nil, fmt.Errorf("could not initialize web page: %w", err)
	}
	return &Web{session: session, host: addr.String(), token: base64.RawURLEncoding.EncodeToString(random), page: page}, nil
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
		var page bytes.Buffer
		if err := w.page.Execute(&page, w.token); err != nil {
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
	switch req.URL.Path {
	case "/api/chat":
		w.handleChat(out, req)
	case "/api/reset":
		if err := w.session.Reset(req.Context()); err != nil {
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "could not clear conversation"})
			return
		}
		writeJSON(out, http.StatusOK, map[string]string{"status": "cleared"})
	default:
		http.NotFound(out, req)
	}
}

func (w *Web) handleChat(out http.ResponseWriter, req *http.Request) {
	var input struct {
		Message string `json:"message"`
	}
	d := json.NewDecoder(http.MaxBytesReader(out, req.Body, 8192))
	d.DisallowUnknownFields()
	if err := d.Decode(&input); err != nil {
		writeJSON(out, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		writeJSON(out, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if strings.TrimSpace(input.Message) == "" || len(input.Message) > 4096 {
		writeJSON(out, http.StatusBadRequest, map[string]string{"error": "message must be between 1 and 4096 bytes"})
		return
	}
	answer, err := w.session.Ask(req.Context(), tools.Admin, input.Message)
	if err != nil {
		writeJSON(out, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(out, http.StatusOK, map[string]string{"answer": answer})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Print("failed to write chat response")
	}
}

const webPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Marmalade chat</title><style nonce="{{.}}">
body{font-family:system-ui,sans-serif;max-width:48rem;margin:2rem auto;padding:0 1rem;background:#fffaf2;color:#29221b}
main{min-height:45vh} .entry{white-space:pre-wrap;overflow-wrap:anywhere;border-bottom:1px solid #ddd;padding:.7rem 0}
textarea{box-sizing:border-box;width:100%;min-height:5rem;font:inherit}button{font:inherit;padding:.5rem 1rem;margin:.5rem .5rem 0 0}
</style></head><body><h1>Marmalade</h1><p>Read-only admin chat. Conversation stays in memory; selected service data is sent to OpenAI.</p>
<main id="messages" aria-live="polite"></main><textarea id="input" maxlength="4096" aria-label="Message"></textarea>
<div><button id="send">Send</button><button id="clear">New conversation</button></div>
<script nonce="{{.}}">
const token={{.}},messages=document.getElementById("messages"),input=document.getElementById("input"),send=document.getElementById("send"),clear=document.getElementById("clear");
function add(who,text){const p=document.createElement("div");p.className="entry";p.textContent=who+": "+text;messages.appendChild(p)}
async function post(path,data){const r=await fetch(path,{method:"POST",headers:{"Content-Type":"application/json","X-Marmalade-Token":token},body:JSON.stringify(data)});const d=await r.json();if(!r.ok)throw new Error(d.error||"Request failed");return d}
send.onclick=async()=>{const text=input.value.trim();if(!text)return;input.value="";add("You",text);send.disabled=true;clear.disabled=true;try{const d=await post("/api/chat",{message:text});add("Marmalade",d.answer)}catch(e){add("Error",e.message)}finally{send.disabled=false;clear.disabled=false}};
clear.onclick=async()=>{clear.disabled=true;send.disabled=true;try{await post("/api/reset",{});messages.replaceChildren()}catch(e){add("Error",e.message)}finally{clear.disabled=false;send.disabled=false}};
</script></body></html>`
