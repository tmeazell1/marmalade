package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type fakeSession struct {
	calls  int
	resets int
	fail   bool
}

func (s *fakeSession) AskWithTrace(_ context.Context, role tools.Role, text string) (string, []agent.ToolTrace, error) {
	s.calls++
	if role != tools.Admin && role != tools.Family {
		return "", nil, errors.New("wrong role")
	}
	if s.fail {
		return "", []agent.ToolTrace{{Name: "get_service_health", Source: "sonarr", Status: "failed"}}, errors.New("tool failed")
	}
	return "Answer to " + text, []agent.ToolTrace{{Name: "get_service_health", Source: "sonarr", Status: "completed"}}, nil
}

var testPassword = strings.Repeat("a", MinPasswordLength)

func newTestWeb(t *testing.T, session Session) *Web {
	t.Helper()
	web, err := NewWeb(session, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	return web
}

func post(web *Web, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "http://127.0.0.1:8787"+path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Origin", "http://127.0.0.1:8787")
	req.Header.Set("X-Marmalade-Token", web.token)
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	web.ServeHTTP(rec, req)
	return rec
}

func signIn(t *testing.T, web *Web) *http.Cookie {
	t.Helper()
	rec := post(web, "/api/login", `{"password":"`+testPassword+`"}`, nil)
	cookies := rec.Result().Cookies()
	if rec.Code != http.StatusOK || len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("sign in failed: %d %v", rec.Code, cookies)
	}
	return cookies[0]
}

func TestWebReturnsTracesWhenToolFails(t *testing.T) {
	web := newTestWeb(t, &fakeSession{fail: true})
	rec := post(web, "/api/chat", `{"message":"Check"}`, signIn(t, web))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"status":"failed"`) {
		t.Fatalf("failure trace missing: %d %s", rec.Code, rec.Body.String())
	}
}

func TestWebRequiresSignInAndSupportsLogout(t *testing.T) {
	session := &fakeSession{}
	web := newTestWeb(t, session)
	if rec := post(web, "/api/chat", `{"message":"Check"}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated chat returned %d", rec.Code)
	}
	if rec := post(web, "/api/chat", `{"message":"Check"}`, newCookie("forged", 60)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("forged session returned %d", rec.Code)
	}
	cookie := signIn(t, web)
	if rec := post(web, "/api/logout", `{}`, cookie); rec.Code != http.StatusOK {
		t.Fatalf("logout returned %d", rec.Code)
	}
	if rec := post(web, "/api/reset", `{}`, cookie); rec.Code != http.StatusUnauthorized || session.calls != 0 || session.resets != 0 {
		t.Fatalf("signed-out session was accepted: %d", rec.Code)
	}
}

func TestWebLocksOutRepeatedFailuresAndExpiresSessions(t *testing.T) {
	web := newTestWeb(t, &fakeSession{})
	now := time.Now()
	web.auth.now = func() time.Time { return now }
	cookie := signIn(t, web)
	for range maxFailures {
		if rec := post(web, "/api/login", `{"password":"wrong"}`, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong password returned %d", rec.Code)
		}
	}
	if rec := post(web, "/api/login", `{"password":"`+testPassword+`"}`, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("lockout not enforced: %d", rec.Code)
	}
	now = now.Add(lockoutDuration + time.Second)
	signIn(t, web)
	now = now.Add(sessionLifetime)
	if rec := post(web, "/api/chat", `{"message":"Check"}`, cookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired session returned %d", rec.Code)
	}
}

type fakeHistory struct {
	saved         [][]string
	purgedForDays []int
}

func (h *fakeHistory) SaveExchange(_ context.Context, conversation, question, answer, tools string, _ time.Time) error {
	h.saved = append(h.saved, []string{conversation, question, answer, tools})
	return nil
}

func (h *fakeHistory) PurgeHistory(_ context.Context, _ time.Time, days int) error {
	h.purgedForDays = append(h.purgedForDays, days)
	return nil
}

func TestRecorderSavesRedactedExchangesPerConversation(t *testing.T) {
	history := &fakeHistory{}
	redact := func(s string) string { return strings.ReplaceAll(s, "hunter", "[REDACTED]") }
	session, err := NewRecorder(context.Background(), &fakeSession{}, history, redact, 30, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(text string) {
		if _, _, err := session.AskWithTrace(context.Background(), tools.Admin, text); err != nil {
			t.Fatal(err)
		}
	}
	ask("hunter")
	if err := session.Reset(context.Background()); err != nil {
		t.Fatal(err)
	}
	ask("second")
	if len(history.saved) != 2 || history.saved[0][1] != "[REDACTED]" || strings.Contains(history.saved[0][2], "hunter") ||
		!strings.Contains(history.saved[0][3], "get_service_health") || history.saved[0][0] == history.saved[1][0] {
		t.Fatalf("unexpected history: %v", history.saved)
	}

	disabled := &fakeHistory{}
	inner := &fakeSession{}
	session, err = NewRecorder(context.Background(), inner, disabled, redact, 0, io.Discard)
	if err != nil || session != Session(inner) || len(disabled.purgedForDays) != 1 || disabled.purgedForDays[0] != 0 {
		t.Fatalf("disabled history should purge and not record: %v %v", disabled.purgedForDays, err)
	}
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
	if session.calls != 1 || session.resets != 1 || !strings.Contains(out.String(), "Answer to Check") || !strings.Contains(out.String(), "get_service_health") {
		t.Fatalf("unexpected CLI behavior: %s", out.String())
	}
}

func TestCLIDisplaysFailedTool(t *testing.T) {
	var out strings.Builder
	err := CLI(context.Background(), &fakeSession{fail: true}, strings.NewReader("Check\n/quit\n"), &out)
	if err != nil || !strings.Contains(out.String(), "get_service_health (sonarr) failed") || !strings.Contains(out.String(), "Error: tool failed") {
		t.Fatalf("failure not displayed: %s (%v)", out.String(), err)
	}
}

func TestWebRequiresLoopbackHostOriginAndToken(t *testing.T) {
	session := &fakeSession{}
	web := newTestWeb(t, session)
	cookie := signIn(t, web)
	newRequest := func(method, host, origin, token, body string) *http.Request {
		req := httptest.NewRequest(method, "http://"+host+"/api/chat", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Origin", origin)
		req.Header.Set("X-Marmalade-Token", token)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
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
	if rec.Code != 200 || session.calls != 1 || !strings.Contains(rec.Body.String(), "Answer to Check") || !strings.Contains(rec.Body.String(), `"name":"get_service_health"`) {
		t.Fatalf("valid request failed: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatal("missing web security policy")
	}
}

func TestWebPageAndInvalidInput(t *testing.T) {
	session := &fakeSession{}
	web := newTestWeb(t, session)
	get := func(cookie *http.Cookie) *httptest.ResponseRecorder {
		page := httptest.NewRequest("GET", "http://127.0.0.1:8787/", nil)
		page.RemoteAddr = "127.0.0.1:1234"
		if cookie != nil {
			page.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		web.ServeHTTP(rec, page)
		return rec
	}
	if rec := get(nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `type="password"`) || strings.Contains(rec.Body.String(), `id="messages"`) {
		t.Fatalf("login page render failed: %d", rec.Code)
	}
	cookie := signIn(t, web)
	rec := get(cookie)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `textContent`) || !strings.Contains(rec.Body.String(), `const token="`+web.token+`"`) {
		t.Fatalf("page render failed: %d", rec.Code)
	}
	rec = post(web, "/api/chat", `{"message":"hello","unexpected":true}`, cookie)
	if rec.Code != http.StatusBadRequest || session.calls != 0 {
		t.Fatal("invalid input reached the session")
	}
	if _, err := NewWeb(session, &net.TCPAddr{IP: net.ParseIP("0.0.0.0"), Port: 8787}, testPassword); err == nil {
		t.Fatal("non-loopback listener accepted")
	}
	if _, err := NewWeb(session, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787}, "short"); err == nil {
		t.Fatal("short password accepted")
	}
}

func TestLiveTargetAuthorizationRejectsOtherItem(t *testing.T) {
	session := &fakeSession{}
	approvals, err := store.Open(t.TempDir() + "\\state.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = approvals.Close() }()
	web, err := NewWebWithLiveTarget(
		session,
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787},
		testPassword,
		approvals,
		nil,
		"ed00ecc33b1546e1a07bc9fa40b58f08",
	)
	if err != nil {
		t.Fatal(err)
	}
	cookie := signIn(t, web)
	for _, path := range []string{"/api/approval/propose", "/api/approval/dispatch", "/api/approval/approve"} {
		body := `{"item_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`
		if path == "/api/approval/dispatch" {
			body = `{"item_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","proposal_id":"p"}`
		}
		rec := post(web, path, body, cookie)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s accepted an item outside exact live authorization: %d", path, rec.Code)
		}
	}
}

func TestProposalUIDoesNotSendProposalIDDuringCreation(t *testing.T) {
	approvals, err := store.Open(t.TempDir() + "\\state.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = approvals.Close() }()
	web, err := NewWebWithApprovals(&fakeSession{}, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787}, testPassword, approvals, nil)
	if err != nil {
		t.Fatal(err)
	}
	cookie := signIn(t, web)
	rec := post(web, "/api/approval/propose", `{"item_id":"ed00ecc33b1546e1a07bc9fa40b58f08","proposal_id":"unexpected"}`, cookie)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid request") {
		t.Fatalf("proposal creation accepted unknown JSON field: %d %s", rec.Code, rec.Body.String())
	}
	page := httptest.NewRequest("GET", "http://127.0.0.1:8787/", nil)
	page.RemoteAddr = "127.0.0.1:1234"
	page.AddCookie(cookie)
	pageRec := httptest.NewRecorder()
	web.ServeHTTP(pageRec, page)
	if !strings.Contains(pageRec.Body.String(), `post("/api/approval/propose",{item_id:item})`) {
		t.Fatal("proposal UI did not use the fixed request shape")
	}
}

func TestProposalPreviewUsesSingleVerifiedItemRead(t *testing.T) {
	const id = "12345678123412341234123456789abc"
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("preview sent non-GET request: %s", r.Method)
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/System/Info":
			_, _ = fmt.Fprint(w, `{"Id":"99999999999999999999999999999999","ServerName":"Synthetic","Version":"10.10.7"}`)
		case "/Items":
			requests++
			if r.URL.Query().Get("Ids") != id {
				t.Error("item lookup did not filter by exact ID")
			}
			_, _ = fmt.Fprintf(w, `{"Items":[{"Id":"%s","Name":"Synthetic episode","Type":"Episode","SeriesId":"abcdefababcdefabcdefabcdefabcdef","ParentIndexNumber":2,"IndexNumber":3}],"TotalRecordCount":1,"StartIndex":0}`, id)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := jellyfin.New(config.Service{URL: server.URL, APIKey: "fake-key"}, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	approvals, err := store.Open(t.TempDir() + "\\state.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = approvals.Close() }()
	web, err := NewWebWithApprovals(&fakeSession{}, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787}, testPassword, approvals, client)
	if err != nil {
		t.Fatal(err)
	}
	rec := post(web, "/api/approval/propose", `{"item_id":"`+id+`"}`, signIn(t, web))
	if rec.Code != http.StatusOK || requests != 1 {
		t.Fatalf("preview failed: status=%d reads=%d body=%s", rec.Code, requests, rec.Body.String())
	}
	var response struct {
		ProposalID string          `json:"proposal_id"`
		Preview    json.RawMessage `json:"preview"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	proposal, err := approvals.GetProposal(context.Background(), response.ProposalID)
	if err != nil {
		t.Fatal(err)
	}
	if string(response.Preview) != proposal.PreviewJSON {
		t.Fatal("returned preview differs from stored approval snapshot")
	}
	if strings.Contains(string(response.Preview), `"recursive"`) {
		t.Fatal("preview claims an unsupported refresh query parameter")
	}
}
