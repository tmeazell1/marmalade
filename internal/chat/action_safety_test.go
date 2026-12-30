package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
)

const safetyItem = "12345678123412341234123456789abc"

func actionFixture(t *testing.T, live bool, hook func(*http.Request)) (*Web, *atomic.Int32) {
	t.Helper()
	writes := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if hook != nil {
			hook(r)
		}
		switch r.URL.Path {
		case "/System/Info":
			_, _ = fmt.Fprint(w, `{"Id":"99999999999999999999999999999999","ServerName":"Synthetic","Version":"10.10.7"}`)
		case "/Items":
			_, _ = fmt.Fprintf(w, `{"Items":[{"Id":"%s","Type":"Episode","SeriesId":"abcdefababcdefabcdefabcdefabcdef","ParentIndexNumber":2,"IndexNumber":3}],"TotalRecordCount":1,"StartIndex":0}`, safetyItem)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client, err := jellyfin.New(config.Service{URL: server.URL, APIKey: "fake-key"}, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.EnableLiveTarget(context.Background(), safetyItem, time.Now()); err != nil {
		t.Fatal(err)
	}
	addr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787}
	var web *Web
	if live {
		web, err = NewWebWithLiveTarget(&fakeSession{}, addr, testPassword, db, client, safetyItem)
	} else {
		web, err = NewWebWithApprovals(&fakeSession{}, addr, testPassword, db, client)
	}
	if err != nil {
		t.Fatal(err)
	}
	return web, writes
}

func createSafetyProposal(t *testing.T, web *Web, cookie *http.Cookie) string {
	t.Helper()
	rec := post(web, "/api/approval/propose", `{"item_id":"`+safetyItem+`"}`, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("proposal: %d %s", rec.Code, rec.Body.String())
	}
	var result struct {
		ProposalID string `json:"proposal_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.ProposalID == "" {
		t.Fatalf("invalid proposal response: %s", rec.Body.String())
	}
	return `{"item_id":"` + safetyItem + `","proposal_id":"` + result.ProposalID + `"}`
}

func TestNoTargetHandlerCannotDispatchSharedLiveGate(t *testing.T) {
	web, writes := actionFixture(t, false, nil)
	cookie := signIn(t, web)
	body := createSafetyProposal(t, web, cookie)
	if rec := post(web, "/api/approval/approve", body, cookie); rec.Code != http.StatusOK {
		t.Fatalf("approval failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := post(web, "/api/approval/dispatch", body, cookie); rec.Code != http.StatusForbidden || writes.Load() != 0 {
		t.Fatalf("unbound handler dispatched: status=%d writes=%d", rec.Code, writes.Load())
	}
}

func TestProposalCannotBeControlledByAnotherSession(t *testing.T) {
	web, writes := actionFixture(t, true, nil)
	owner, other := signIn(t, web), signIn(t, web)
	body := createSafetyProposal(t, web, owner)
	for _, path := range []string{"/api/approval/approve", "/api/approval/reject", "/api/approval/cancel", "/api/approval/dispatch"} {
		if rec := post(web, path, body, other); rec.Code != http.StatusForbidden {
			t.Fatalf("%s allowed another session: %d", path, rec.Code)
		}
	}
	if rec := post(web, "/api/approval/approve", body, owner); rec.Code != http.StatusOK {
		t.Fatalf("owner approval failed: %d", rec.Code)
	}
	if rec := post(web, "/api/approval/dispatch", body, other); rec.Code != http.StatusForbidden || writes.Load() != 0 {
		t.Fatalf("another session dispatched: %d writes=%d", rec.Code, writes.Load())
	}
}

func TestAuthorizedDispatchIsLimitedToOneAttempt(t *testing.T) {
	web, writes := actionFixture(t, true, nil)
	cookie := signIn(t, web)
	for attempt := 0; attempt < 2; attempt++ {
		body := createSafetyProposal(t, web, cookie)
		if rec := post(web, "/api/approval/approve", body, cookie); rec.Code != http.StatusOK {
			t.Fatalf("approval failed: %d %s", rec.Code, rec.Body.String())
		}
		rec := post(web, "/api/approval/dispatch", body, cookie)
		if attempt == 0 {
			if rec.Code != http.StatusOK || rec.Body.String() != "{\"status\":\"accepted/unconfirmed\"}\n" {
				t.Fatalf("authorized dispatch failed: %d %s", rec.Code, rec.Body.String())
			}
		} else if rec.Code != http.StatusConflict {
			t.Fatalf("second dispatch was not blocked: %d %s", rec.Code, rec.Body.String())
		}
	}
	if writes.Load() != 1 {
		t.Fatalf("synthetic service received %d writes", writes.Load())
	}
}

func TestRevocationDuringDispatchPreviewBlocksServiceWrite(t *testing.T) {
	for _, mode := range []string{"logout", "expiry"} {
		t.Run(mode, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var reads atomic.Int32
			web, writes := actionFixture(t, true, func(r *http.Request) {
				if r.URL.Path == "/System/Info" && reads.Add(1) == 3 {
					close(entered)
					<-release
				}
			})
			now := time.Now()
			var clock atomic.Int64
			clock.Store(now.UnixNano())
			web.auth.now = func() time.Time { return time.Unix(0, clock.Load()) }
			cookie := signIn(t, web)
			body := createSafetyProposal(t, web, cookie)
			if rec := post(web, "/api/approval/approve", body, cookie); rec.Code != http.StatusOK {
				t.Fatalf("approval failed: %d", rec.Code)
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- post(web, "/api/approval/dispatch", body, cookie) }()
			<-entered
			if mode == "logout" {
				if rec := post(web, "/api/logout", `{}`, cookie); rec.Code != http.StatusOK {
					t.Fatalf("logout failed: %d", rec.Code)
				}
			} else {
				clock.Store(now.Add(sessionLifetime).UnixNano())
			}
			close(release)
			rec := <-done
			if rec.Code != http.StatusUnauthorized || writes.Load() != 0 {
				t.Fatalf("revoked session dispatched: %d writes=%d", rec.Code, writes.Load())
			}
		})
	}
}
