package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/approval"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/store"
)

const liveSeriesBody = `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"none","monitor_new_items":"none","season_folder":true,"search_missing":false}`

func liveSeriesFixture(t *testing.T) (*Web, *seriesPreviewFixture, *store.Store) {
	t.Helper()
	web, fixture := newSeriesPreviewFixture(t)
	db := seriesProposalStore(t, web)
	var err error
	web, err = NewWebWithLiveSeriesTarget(web, web.sonarr, web.redact, 123)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnableLiveSeriesTarget(context.Background(), 123, web.seriesEndpointRef, time.Now()); err != nil {
		t.Fatal(err)
	}
	return web, fixture, db
}

func liveSeriesProposal(t *testing.T, web *Web, cookie *http.Cookie) string {
	t.Helper()
	rec := post(web, "/api/series-add/live-propose", liveSeriesBody, cookie)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "/private/") || strings.Contains(rec.Body.String(), "fake-key") {
		t.Fatalf("live proposal failed or leaked: %d %s", rec.Code, rec.Body.String())
	}
	var result struct {
		ID string `json:"proposal_id"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.ID == "" {
		t.Fatal("invalid live proposal response")
	}
	return result.ID
}

func approveLiveSeries(t *testing.T, web *Web, cookie *http.Cookie, id string) {
	t.Helper()
	rec := post(web, "/api/series-add/live-approve", seriesDecisionBody(id), cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("live approval failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLiveSeriesAddClaimsOnceAcrossConcurrentProposals(t *testing.T) {
	web, fixture, db := liveSeriesFixture(t)
	fixture.writeHook = func(w http.ResponseWriter, req *http.Request) {
		var draft sonarr.SeriesAddRequest
		if req.URL.Path != "/api/v3/series" || req.Header.Get("X-Api-Key") != "fake-key" ||
			json.NewDecoder(req.Body).Decode(&draft) != nil || !draft.ValidForInitialAdd() || draft.TVDBID != 123 {
			t.Error("unexpected Sonarr add request")
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 42, "title": draft.Title, "tvdbId": draft.TVDBID,
			"qualityProfileId": draft.QualityProfileID, "rootFolderPath": draft.RootFolderPath,
			"seriesType": draft.SeriesType, "seasonFolder": draft.SeasonFolder,
			"monitored": draft.Monitored, "monitorNewItems": draft.MonitorNewItems,
		})
	}
	cookie := signIn(t, web)
	first, second := liveSeriesProposal(t, web, cookie), liveSeriesProposal(t, web, cookie)
	approveLiveSeries(t, web, cookie, first)
	approveLiveSeries(t, web, cookie, second)
	results := make(chan int, 2)
	for _, id := range []string{first, second} {
		go func(id string) {
			results <- post(web, "/api/series-add/live-dispatch", seriesDecisionBody(id), cookie).Code
		}(id)
	}
	a, b := <-results, <-results
	if !((a == http.StatusOK && b == http.StatusConflict) || (b == http.StatusOK && a == http.StatusConflict)) || fixture.writes.Load() != 1 {
		t.Fatalf("expected one dispatch: statuses=%d,%d writes=%d", a, b, fixture.writes.Load())
	}
	accepted := 0
	for _, id := range []string{first, second} {
		proposal, err := db.GetProposal(context.Background(), id)
		if err != nil || strings.Contains(proposal.PreviewJSON, "/private/") {
			t.Fatalf("proposal persistence failed or leaked: %v", err)
		}
		if proposal.State == approval.Accepted {
			accepted++
			events, err := db.ApprovalAuditEvents(context.Background(), id)
			if err != nil || len(events) != 4 {
				t.Fatalf("missing dispatch audit: %d %v", len(events), err)
			}
		}
	}
	if accepted != 1 {
		t.Fatalf("expected one accepted proposal, got %d", accepted)
	}
}

func TestLiveSeriesAddUnknownNeverRetries(t *testing.T) {
	web, fixture, db := liveSeriesFixture(t)
	fixture.writeHook = func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "private upstream failure", http.StatusInternalServerError)
	}
	cookie := signIn(t, web)
	id := liveSeriesProposal(t, web, cookie)
	approveLiveSeries(t, web, cookie, id)
	rec := post(web, "/api/series-add/live-dispatch", seriesDecisionBody(id), cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"unknown"`) || strings.Contains(rec.Body.String(), "private") {
		t.Fatalf("unknown result not safely reported: %d %s", rec.Code, rec.Body.String())
	}
	proposal, err := db.GetProposal(context.Background(), id)
	if err != nil || proposal.State != approval.Unknown {
		t.Fatalf("unknown result not persisted: %v", err)
	}
	if rec := post(web, "/api/series-add/live-dispatch", seriesDecisionBody(id), cookie); rec.Code != http.StatusConflict || fixture.writes.Load() != 1 {
		t.Fatalf("unknown result retried: status=%d writes=%d", rec.Code, fixture.writes.Load())
	}
}

func TestLiveSeriesAddRejectsUnauthorizedAndStaleRequests(t *testing.T) {
	web, fixture, _ := liveSeriesFixture(t)
	owner, other := signIn(t, web), signIn(t, web)
	for _, body := range []string{seriesPreviewBody, strings.Replace(liveSeriesBody, `"tvdb_id":123`, `"tvdb_id":124`, 1)} {
		if rec := post(web, "/api/series-add/live-propose", body, owner); rec.Code != http.StatusForbidden {
			t.Fatalf("unapproved target or search accepted: %d", rec.Code)
		}
	}
	if rec := post(web, "/api/series-add/live-propose", liveSeriesBody, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated live proposal: %d", rec.Code)
	}
	testID := createSeriesProposal(t, web, owner)
	if rec := post(web, "/api/series-add/live-approve", seriesDecisionBody(testID), owner); rec.Code != http.StatusNotFound {
		t.Fatalf("test proposal accepted as live: %d", rec.Code)
	}
	id := liveSeriesProposal(t, web, owner)
	for _, path := range []string{"/api/series-add/confirm", "/api/series-add/live-approve", "/api/series-add/live-dispatch"} {
		cookie := other
		if path == "/api/series-add/confirm" {
			cookie = owner
		}
		if rec := post(web, path, seriesDecisionBody(id), cookie); rec.Code != http.StatusNotFound {
			t.Fatalf("proposal isolation failed: %s %d", path, rec.Code)
		}
	}
	if rec := post(web, "/api/series-add/live-dispatch", seriesDecisionBody(id), owner); rec.Code != http.StatusConflict {
		t.Fatalf("unapproved dispatch accepted: %d", rec.Code)
	}
	approveLiveSeries(t, web, owner, id)
	fixture.mu.Lock()
	fixture.roots = `[{"id":5,"path":"/private/changed","accessible":true}]`
	fixture.mu.Unlock()
	if rec := post(web, "/api/series-add/live-dispatch", seriesDecisionBody(id), owner); rec.Code != http.StatusConflict || fixture.writes.Load() != 0 {
		t.Fatalf("stale dispatch accepted: %d writes=%d", rec.Code, fixture.writes.Load())
	}
}

func TestLiveSeriesAddHonorsRevocationAndKillSwitch(t *testing.T) {
	web, fixture, db := liveSeriesFixture(t)
	cookie := signIn(t, web)
	id := liveSeriesProposal(t, web, cookie)
	approveLiveSeries(t, web, cookie, id)
	entered, release := make(chan struct{}), make(chan struct{})
	fixture.mu.Lock()
	fixture.hook = func(req *http.Request) {
		if req.URL.Path == "/api/v3/series/lookup" {
			close(entered)
			<-release
		}
	}
	fixture.mu.Unlock()
	result := make(chan int, 1)
	go func() { result <- post(web, "/api/series-add/live-dispatch", seriesDecisionBody(id), cookie).Code }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("dispatch lookup did not start")
	}
	if rec := post(web, "/api/logout", `{}`, cookie); rec.Code != http.StatusOK {
		close(release)
		t.Fatal("logout failed")
	}
	close(release)
	if code := <-result; code != http.StatusUnauthorized || fixture.writes.Load() != 0 {
		t.Fatalf("revoked dispatch succeeded: status=%d writes=%d", code, fixture.writes.Load())
	}
	fixture.mu.Lock()
	fixture.hook = nil
	fixture.mu.Unlock()
	cookie = signIn(t, web)
	id = liveSeriesProposal(t, web, cookie)
	approveLiveSeries(t, web, cookie, id)
	if err := db.SetLiveActionsEnabled(context.Background(), false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if rec := post(web, "/api/series-add/live-dispatch", seriesDecisionBody(id), cookie); rec.Code != http.StatusConflict || fixture.writes.Load() != 0 {
		t.Fatalf("disabled dispatch succeeded: status=%d writes=%d", rec.Code, fixture.writes.Load())
	}
}

func TestLiveSeriesAddFailsClosedOnStorageFailure(t *testing.T) {
	web, fixture, db := liveSeriesFixture(t)
	cookie := signIn(t, web)
	id := liveSeriesProposal(t, web, cookie)
	approveLiveSeries(t, web, cookie, id)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if rec := post(web, "/api/series-add/live-dispatch", seriesDecisionBody(id), cookie); rec.Code != http.StatusServiceUnavailable || fixture.writes.Load() != 0 {
		t.Fatalf("dispatch after storage failure: status=%d writes=%d", rec.Code, fixture.writes.Load())
	}
}

func TestLiveSeriesAddRejectsUnreviewedVersionExpiryAndMissingCSRF(t *testing.T) {
	web, fixture, _ := liveSeriesFixture(t)
	now := time.Now()
	web.auth.now = func() time.Time { return now }
	cookie := signIn(t, web)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/series-add/live-propose", strings.NewReader(liveSeriesBody))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	web.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("request without origin and CSRF token accepted: %d", rec.Code)
	}
	fixture.mu.Lock()
	fixture.status = `{"appName":"Sonarr","version":"4.0.20.1"}`
	fixture.mu.Unlock()
	if rec := post(web, "/api/series-add/live-propose", liveSeriesBody, cookie); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unreviewed live proposal accepted: %d", rec.Code)
	}
	fixture.mu.Lock()
	fixture.status = `{"appName":"Sonarr","version":"4.0.19.2979"}`
	fixture.mu.Unlock()
	id := liveSeriesProposal(t, web, cookie)
	approveLiveSeries(t, web, cookie, id)
	now = now.Add(6 * time.Minute)
	if rec := post(web, "/api/series-add/live-dispatch", seriesDecisionBody(id), cookie); rec.Code != http.StatusConflict || fixture.writes.Load() != 0 {
		t.Fatalf("expired live dispatch accepted: status=%d writes=%d", rec.Code, fixture.writes.Load())
	}
}
