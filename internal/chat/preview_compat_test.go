package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
)

func Test101111PreviewCannotDispatchEvenWithLiveGateEnabled(t *testing.T) {
	const id = "12345678123412341234123456789abc"
	writes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes++
			http.Error(w, "unexpected write", http.StatusInternalServerError)
			return
		}
		switch r.URL.Path {
		case "/System/Info":
			_, _ = fmt.Fprint(w, `{"Id":"99999999999999999999999999999999","ServerName":"Synthetic","Version":"10.11.11"}`)
		case "/Items":
			_, _ = fmt.Fprintf(w, `{"Items":[{"Id":"%s","Type":"Episode","SeriesId":"abcdefababcdefabcdefabcdefabcdef","ParentIndexNumber":2,"IndexNumber":3}],"TotalRecordCount":1,"StartIndex":0}`, id)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := jellyfin.New(config.Service{URL: server.URL, APIKey: "fake-key"}, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	approvals, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = approvals.Close() }()
	if err := approvals.EnableLiveTarget(context.Background(), id, time.Now()); err != nil {
		t.Fatal(err)
	}
	web, err := NewWebWithLiveTarget(&fakeSession{}, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787}, testPassword, approvals, client, id)
	if err != nil {
		t.Fatal(err)
	}
	cookie := signIn(t, web)
	rec := post(web, "/api/approval/propose", `{"item_id":"`+id+`"}`, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview failed: %d %s", rec.Code, rec.Body.String())
	}
	var response struct {
		ProposalID string `json:"proposal_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.ProposalID == "" {
		t.Fatal("missing proposal ID")
	}
	body := `{"item_id":"` + id + `","proposal_id":"` + response.ProposalID + `"}`
	rec = post(web, "/api/approval/approve", body, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("approval failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = post(web, "/api/approval/dispatch", body, cookie)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not enabled") || writes != 0 {
		t.Fatalf("10.11.11 dispatch was not blocked: %d writes=%d", rec.Code, writes)
	}
}
