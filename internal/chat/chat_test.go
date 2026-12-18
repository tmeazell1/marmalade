package chat

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/tools"
)

type fakeSession struct {
	calls  int
	resets int
}

func (s *fakeSession) Ask(_ context.Context, role tools.Role, text string) (string, error) {
	s.calls++
	if role != tools.Admin {
		return "", errors.New("wrong role")
	}
	return "Answer to " + text, nil
}

func (s *fakeSession) Reset(context.Context) error {
	s.resets++
	return nil
}

func TestCLIConversationAndReset(t *testing.T) {
	session := &fakeSession{}
	var out strings.Builder
	if err := CLI(context.Background(), session, strings.NewReader("Check\n/clear\n/quit\n"), &out); err != nil {
		t.Fatal(err)
	}
	if session.calls != 1 || session.resets != 1 || !strings.Contains(out.String(), "Answer to Check") {
		t.Fatalf("unexpected CLI behavior: %s", out.String())
	}
}

func TestWebRequiresLoopbackHostOriginAndToken(t *testing.T) {
	session := &fakeSession{}
	addr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787}
	web, err := NewWeb(session, addr)
	if err != nil {
		t.Fatal(err)
	}
	newRequest := func(method, host, origin, token, body string) *http.Request {
		req := httptest.NewRequest(method, "http://"+host+"/api/chat", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Marmalade-Token", token)
		req.Header.Set("Content-Type", "application/json")
		return req
	}
	validOrigin := "http://127.0.0.1:8787"
	cases := []struct {
		host, origin, token string
		remote              string
	}{
		{"attacker.test:8787", validOrigin, web.token, "127.0.0.1:1234"},
		{"127.0.0.1:8787", "https://attacker.test", web.token, "127.0.0.1:1234"},
		{"127.0.0.1:8787", validOrigin, "wrong", "127.0.0.1:1234"},
		{"127.0.0.1:8787", validOrigin, web.token, "192.0.2.1:1234"},
	}
	for _, tc := range cases {
		req := newRequest("POST", tc.host, tc.origin, tc.token, `{"message":"Check"}`)
		req.RemoteAddr = tc.remote
		rec := httptest.NewRecorder()
		web.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("unsafe request was accepted: %d", rec.Code)
		}
	}
	if session.calls != 0 {
		t.Fatal("unsafe request reached session")
	}
	req := newRequest("POST", web.host, validOrigin, web.token, `{"message":"Check"}`)
	rec := httptest.NewRecorder()
	web.ServeHTTP(rec, req)
	if rec.Code != 200 || session.calls != 1 || !strings.Contains(rec.Body.String(), "Answer to Check") {
		t.Fatalf("valid request failed: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatal("missing web security policy")
	}
}

func TestWebPageAndInvalidInput(t *testing.T) {
	session := &fakeSession{}
	web, err := NewWeb(session, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787})
	if err != nil {
		t.Fatal(err)
	}
	page := httptest.NewRequest("GET", "http://127.0.0.1:8787/", nil)
	page.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	web.ServeHTTP(rec, page)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `textContent`) || !strings.Contains(rec.Body.String(), `const token="`+web.token+`"`) {
		t.Fatalf("page render failed: %d", rec.Code)
	}
	req := httptest.NewRequest("POST", "http://127.0.0.1:8787/api/chat", strings.NewReader(`{"message":"hello","unexpected":true}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Origin", "http://127.0.0.1:8787")
	req.Header.Set("X-Marmalade-Token", web.token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	web.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || session.calls != 0 {
		t.Fatal("invalid input reached the session")
	}
	if _, err := NewWeb(session, &net.TCPAddr{IP: net.ParseIP("0.0.0.0"), Port: 8787}); err == nil {
		t.Fatal("non-loopback listener accepted")
	}
}
