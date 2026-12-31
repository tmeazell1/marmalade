package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/approval"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
)

func TestResolveHouseholdSeriesRequiresOneExactTitleAndYear(t *testing.T) {
	for _, tc := range []struct {
		name, title, response string
		year                  int
		want                  int
	}{
		{"unique", "Jury Duty", `[{"title":"Jury Duty","year":2023,"tvdbId":123},{"title":"Jury Duty","year":1995,"tvdbId":456}]`, 2023, 123},
		{"case insensitive", "jury duty", `[{"title":"Jury Duty","year":2023,"tvdbId":123}]`, 2023, 123},
		{"ambiguous", "Jury Duty", `[{"title":"Jury Duty","year":2023,"tvdbId":123},{"title":"Jury Duty","year":2023,"tvdbId":456}]`, 2023, 0},
		{"wrong year", "Jury Duty", `[{"title":"Jury Duty","year":1995,"tvdbId":123}]`, 2023, 0},
		{"partial title", "Jury", `[{"title":"Jury Duty","year":2023,"tvdbId":123}]`, 2023, 0},
		{"invalid candidate", "Jury Duty", `[{"title":"Jury Duty","year":2023,"tvdbId":0}]`, 2023, 0},
		{"path", "/private/path", `[]`, 2023, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v3/series/lookup" || r.URL.Query().Get("term") != tc.title {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
				}
				_, _ = fmt.Fprint(w, tc.response)
			}))
			defer server.Close()
			client, err := sonarr.New(config.Service{URL: server.URL, APIKey: "fake-key"}, httpclient.New(nil))
			if err != nil {
				t.Fatal(err)
			}
			web := &Web{sonarr: client}
			got, err := web.resolveHouseholdSeries(context.Background(), tc.title, tc.year)
			if got != tc.want || (err != nil) != (tc.want == 0) {
				t.Fatalf("got %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}

type seriesPreviewFixture struct {
	url       string
	mu        sync.RWMutex
	status    string
	profiles  string
	roots     string
	disk      string
	tags      string
	managed   string
	lookup    string
	hook      func(*http.Request)
	writeHook func(http.ResponseWriter, *http.Request)
	writes    atomic.Int32
	reads     atomic.Int32
}

func seriesProposalStore(t *testing.T, web *Web) *store.Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	web.approvals = db
	return db
}

func createSeriesProposal(t *testing.T, web *Web, cookie *http.Cookie) string {
	t.Helper()
	rec := post(web, "/api/series-add/propose", seriesPreviewBody, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("series proposal failed: %d %s", rec.Code, rec.Body.String())
	}
	var response struct {
		ProposalID string `json:"proposal_id"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.ProposalID == "" {
		t.Fatal("series proposal response is invalid")
	}
	if strings.Contains(rec.Body.String(), "/private/") || strings.Contains(rec.Body.String(), "fake-key") {
		t.Fatal("series proposal response exposed private data")
	}
	return response.ProposalID
}

func seriesDecisionBody(id string) string {
	return `{"proposal_id":"` + id + `"}`
}

func TestSeriesProposalConfirmationIsSessionBoundAndNonExecutable(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	db := seriesProposalStore(t, web)
	owner, other := signIn(t, web), signIn(t, web)
	id := createSeriesProposal(t, web, owner)
	for _, path := range []string{"/api/series-add/confirm", "/api/series-add/cancel"} {
		if rec := post(web, path, seriesDecisionBody(id), other); rec.Code != http.StatusNotFound {
			t.Fatalf("another session controlled series proposal: %d", rec.Code)
		}
	}
	episodeBody := `{"proposal_id":"` + id + `","item_id":"` + safetyItem + `"}`
	for _, path := range []string{"/api/approval/approve", "/api/approval/cancel"} {
		if rec := post(web, path, episodeBody, owner); rec.Code != http.StatusNotFound {
			t.Fatalf("episode route accepted series proposal: %d", rec.Code)
		}
	}
	rec := post(web, "/api/series-add/confirm", seriesDecisionBody(id), owner)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"approved"`) {
		t.Fatalf("confirmation failed: %d %s", rec.Code, rec.Body.String())
	}
	proposal, err := db.GetProposal(context.Background(), id)
	if err != nil || proposal.State != approval.Approved || proposal.Action != store.SonarrSeriesAddAction {
		t.Fatalf("confirmation not persisted: %v", err)
	}
	if strings.Contains(proposal.PreviewJSON, "/private/") || strings.Contains(proposal.PreviewJSON, "fake-key") ||
		strings.Contains(proposal.PreviewJSON, owner.Value) {
		t.Fatal("persisted proposal exposed private data")
	}
	events, err := db.ApprovalAuditEvents(context.Background(), id)
	if err != nil || len(events) != 2 || events[0].Outcome != "proposed" || events[1].Outcome != "approved" {
		t.Fatalf("proposal audit is incomplete: %v", err)
	}
	if rec := post(web, "/api/series-add/dispatch", seriesDecisionBody(id), owner); rec.Code != http.StatusNotFound || fixture.writes.Load() != 0 {
		t.Fatalf("series dispatch became available: %d writes=%d", rec.Code, fixture.writes.Load())
	}
}

func TestSeriesProposalRejectsChangedOrUnreviewedData(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*seriesPreviewFixture)
	}{
		{"destination path", func(f *seriesPreviewFixture) { f.roots = `[{"id":5,"path":"/private/other","accessible":true}]` }},
		{"profile", func(f *seriesPreviewFixture) { f.profiles = `[{"id":3,"name":"Different"}]` }},
		{"title", func(f *seriesPreviewFixture) {
			f.lookup = `[{"title":"Changed","tvdbId":123,"year":2024,"seriesType":"standard","seasons":[{"seasonNumber":0},{"seasonNumber":1},{"seasonNumber":2}]}]`
		}},
		{"duplicate", func(f *seriesPreviewFixture) { f.managed = `[{"id":1,"title":"Fixture","tvdbId":123}]` }},
		{"version", func(f *seriesPreviewFixture) { f.status = `{"appName":"Sonarr","version":"4.0.20.1"}` }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			web, fixture := newSeriesPreviewFixture(t)
			db := seriesProposalStore(t, web)
			cookie := signIn(t, web)
			id := createSeriesProposal(t, web, cookie)
			fixture.mu.Lock()
			tc.change(fixture)
			fixture.mu.Unlock()
			rec := post(web, "/api/series-add/confirm", seriesDecisionBody(id), cookie)
			if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "/private/") || fixture.writes.Load() != 0 {
				t.Fatalf("changed proposal accepted or leaked: %d %s", rec.Code, rec.Body.String())
			}
			proposal, err := db.GetProposal(context.Background(), id)
			if err != nil || proposal.State != approval.Proposed {
				t.Fatalf("stale proposal changed state: %v", err)
			}
		})
	}
	web, fixture := newSeriesPreviewFixture(t)
	seriesProposalStore(t, web)
	fixture.mu.Lock()
	fixture.status = `{"appName":"Sonarr","version":"4.0.20.1"}`
	fixture.mu.Unlock()
	if rec := post(web, "/api/series-add/propose", seriesPreviewBody, signIn(t, web)); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unreviewed version allowed a proposal: %d", rec.Code)
	}
}

func TestSeriesConfirmationRechecksRevocationAndExpiry(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	db := seriesProposalStore(t, web)
	now := time.Now()
	var clock atomic.Int64
	clock.Store(now.UnixNano())
	web.auth.now = func() time.Time { return time.Unix(0, clock.Load()) }
	cookie := signIn(t, web)
	expiredID := createSeriesProposal(t, web, cookie)
	clock.Store(now.Add(6 * time.Minute).UnixNano())
	if rec := post(web, "/api/series-add/confirm", seriesDecisionBody(expiredID), cookie); rec.Code != http.StatusConflict {
		t.Fatalf("expired proposal confirmed: %d", rec.Code)
	}
	id := createSeriesProposal(t, web, cookie)
	entered, release := make(chan struct{}), make(chan struct{})
	fixture.mu.Lock()
	fixture.hook = func(req *http.Request) {
		if req.URL.Path == "/api/v3/series/lookup" {
			close(entered)
			<-release
		}
	}
	fixture.mu.Unlock()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- post(web, "/api/series-add/confirm", seriesDecisionBody(id), cookie) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("confirmation lookup did not start")
	}
	if rec := post(web, "/api/logout", `{}`, cookie); rec.Code != http.StatusOK {
		close(release)
		t.Fatal("logout failed")
	}
	close(release)
	if rec := <-done; rec.Code != http.StatusUnauthorized || fixture.writes.Load() != 0 {
		t.Fatalf("revoked session confirmed: %d", rec.Code)
	}
	proposal, err := db.GetProposal(context.Background(), id)
	if err != nil || proposal.State != approval.Proposed {
		t.Fatalf("revoked proposal changed state: %v", err)
	}
}

func TestConcurrentSeriesConfirmationsOnlyCommitOnce(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	db := seriesProposalStore(t, web)
	cookie := signIn(t, web)
	id := createSeriesProposal(t, web, cookie)
	results := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- post(web, "/api/series-add/confirm", seriesDecisionBody(id), cookie).Code }()
	}
	first, second := <-results, <-results
	if !((first == http.StatusOK && second == http.StatusConflict) || (second == http.StatusOK && first == http.StatusConflict)) {
		t.Fatalf("unexpected concurrent confirmation results: %d %d", first, second)
	}
	events, err := db.ApprovalAuditEvents(context.Background(), id)
	if err != nil || len(events) != 2 || fixture.writes.Load() != 0 {
		t.Fatalf("unexpected audit or writes: events=%d writes=%d err=%v", len(events), fixture.writes.Load(), err)
	}
}

func TestSeriesProposalCancellationAndRestart(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	db := seriesProposalStore(t, web)
	cookie := signIn(t, web)
	id := createSeriesProposal(t, web, cookie)
	if rec := post(web, "/api/series-add/confirm", `{"proposal_id":"`+id+`","tvdb_id":999}`, cookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("additional confirmation fields were accepted: %d", rec.Code)
	}
	if rec := post(web, "/api/series-add/cancel", seriesDecisionBody(id), cookie); rec.Code != http.StatusOK {
		t.Fatalf("proposal cancellation failed: %d", rec.Code)
	}
	if rec := post(web, "/api/series-add/confirm", seriesDecisionBody(id), cookie); rec.Code != http.StatusConflict {
		t.Fatalf("cancelled proposal was confirmed: %d", rec.Code)
	}
	proposal, err := db.GetProposal(context.Background(), id)
	if err != nil || proposal.State != approval.Cancelled {
		t.Fatalf("cancellation was not persisted: %v", err)
	}
	activeID := createSeriesProposal(t, web, cookie)
	fresh := newTestWeb(t, &fakeSession{})
	fresh.approvals = db
	fresh, err = NewWebWithSeriesAddPreview(fresh, web.sonarr, web.redact)
	if err != nil {
		t.Fatal(err)
	}
	if rec := post(fresh, "/api/series-add/cancel", seriesDecisionBody(activeID), cookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old session survived restart: %d", rec.Code)
	}
	if rec := post(fresh, "/api/series-add/cancel", seriesDecisionBody(activeID), signIn(t, fresh)); rec.Code != http.StatusNotFound || fixture.writes.Load() != 0 {
		t.Fatalf("new session accessed old proposal: %d", rec.Code)
	}
}

func TestSeriesProposalSurfacesStorageFailures(t *testing.T) {
	web, _ := newSeriesPreviewFixture(t)
	db := seriesProposalStore(t, web)
	cookie := signIn(t, web)
	id := createSeriesProposal(t, web, cookie)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if rec := post(web, "/api/series-add/confirm", seriesDecisionBody(id), cookie); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("storage read failure was not surfaced: %d", rec.Code)
	}
	if rec := post(web, "/api/series-add/propose", seriesPreviewBody, cookie); rec.Code != http.StatusInternalServerError {
		t.Fatalf("storage write failure was not surfaced: %d", rec.Code)
	}
}

func newSeriesPreviewFixture(t *testing.T) (*Web, *seriesPreviewFixture) {
	t.Helper()
	fixture := &seriesPreviewFixture{
		status:   `{"appName":"Sonarr","version":"4.0.19.2979","appData":"/private/config","apiKey":"fake-key"}`,
		profiles: `[{"id":3,"name":"HD fake-key"}]`,
		roots:    `[{"id":5,"path":"/private/media","accessible":true},{"id":6,"path":"/private/offline","accessible":false}]`,
		managed:  `[{"id":8,"title":"Other series","tvdbId":456}]`,
		disk:     `[{"path":"/private","freeSpace":500,"totalSpace":1000}]`,
		tags:     `[]`,
		lookup:   `[{"title":"Fixture Series","tvdbId":123,"year":2024,"seriesType":"standard","seasons":[{"seasonNumber":2},{"seasonNumber":0},{"seasonNumber":1}]}]`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet {
			fixture.writes.Add(1)
			fixture.mu.RLock()
			writeHook := fixture.writeHook
			fixture.mu.RUnlock()
			if writeHook != nil {
				writeHook(w, req)
				return
			}
			http.Error(w, "unexpected write", http.StatusMethodNotAllowed)
			return
		}
		fixture.reads.Add(1)
		if req.Header.Get("X-Api-Key") != "fake-key" {
			t.Error("Sonarr request missing authentication")
		}
		fixture.mu.RLock()
		status, profiles, roots, managed, lookup, hook := fixture.status, fixture.profiles, fixture.roots, fixture.managed, fixture.lookup, fixture.hook
		disk, tags := fixture.disk, fixture.tags
		fixture.mu.RUnlock()
		if hook != nil {
			hook(req)
		}
		switch req.URL.Path {
		case "/api/v3/diskspace":
			_, _ = fmt.Fprint(w, disk)
		case "/api/v3/tag":
			_, _ = fmt.Fprint(w, tags)
		case "/api/v3/system/status":
			_, _ = fmt.Fprint(w, status)
		case "/api/v3/qualityprofile":
			_, _ = fmt.Fprint(w, profiles)
		case "/api/v3/rootfolder":
			_, _ = fmt.Fprint(w, roots)
		case "/api/v3/series":
			_, _ = fmt.Fprint(w, managed)
		case "/api/v3/series/lookup":
			if term := req.URL.Query().Get("term"); (term != "tvdb:123" && term != "Fixture Series") || len(req.URL.Query()) != 1 {
				t.Error("preview did not perform an exact TVDB lookup")
			}
			_, _ = fmt.Fprint(w, lookup)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	fixture.url = server.URL
	service := config.Service{URL: server.URL, APIKey: "fake-key"}
	client, err := sonarr.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	web := newTestWeb(t, &fakeSession{})
	web, err = NewWebWithSeriesAddPreview(web, client, (config.Config{Sonarr: service}).Redactor())
	if err != nil {
		t.Fatal(err)
	}
	return web, fixture
}

const seriesPreviewBody = `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"all","monitor_new_items":"all","season_folder":true,"search_missing":true}`

func TestSeriesAddPreviewUsesFreshReadOnlyData(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	cookie := signIn(t, web)
	options := post(web, "/api/series-add/options", `{}`, cookie)
	if options.Code != http.StatusOK || !strings.Contains(options.Body.String(), `"label":"HD [REDACTED]"`) ||
		!strings.Contains(options.Body.String(), `"id":5`) || strings.Contains(options.Body.String(), `"id":6`) {
		t.Fatalf("unexpected options: %d %s", options.Code, options.Body.String())
	}
	preview := post(web, "/api/series-add/preview", seriesPreviewBody, cookie)
	body := preview.Body.String()
	for _, expected := range []string{`"preview_only":true`, `"tvdb_id":123`, `"known_seasons":[0,1,2]`,
		`"monitor":"all"`, `"monitor_new_items":"all"`, `"season_folder":true`, `"search_missing":true`,
		`"id":3`, `"id":5`, `"reviewed_version":true`, "nothing was added or approved", "excludes specials"} {
		if !strings.Contains(body, expected) {
			t.Errorf("preview missing %q: %s", expected, body)
		}
	}
	if preview.Code != http.StatusOK || strings.Contains(body, "/private/") || strings.Contains(body, "fake-key") {
		t.Fatalf("preview failed or leaked data: %d %s", preview.Code, body)
	}
	for _, path := range []string{"/api/series-add/dispatch", "/api/series-add/approve", "/api/series-add/add"} {
		if rec := post(web, path, seriesPreviewBody, cookie); rec.Code != http.StatusNotFound {
			t.Fatalf("unexpected series write endpoint %s: %d", path, rec.Code)
		}
	}
	if fixture.writes.Load() != 0 {
		t.Fatalf("sent %d service writes", fixture.writes.Load())
	}
}

func TestSeriesPreviewSupportsNoMonitoringAndNoSearch(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	body := `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"none","monitor_new_items":"none","season_folder":false,"search_missing":false}`
	rec := post(web, "/api/series-add/preview", body, signIn(t, web))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"monitor":"none"`) ||
		!strings.Contains(rec.Body.String(), `"monitor_new_items":"none"`) ||
		!strings.Contains(rec.Body.String(), `"season_folder":false`) ||
		!strings.Contains(rec.Body.String(), `"search_missing":false`) || fixture.writes.Load() != 0 {
		t.Fatalf("unexpected planning preview: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSeriesAddPreviewRejectsUnsafeOrStaleInputs(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		change     func(*seriesPreviewFixture)
		wantStatus int
		wantReads  int32
	}{
		{"missing search setting", `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"all","monitor_new_items":"all","season_folder":true}`, nil, 400, 0},
		{"missing future setting", `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"all","season_folder":true,"search_missing":false}`, nil, 400, 0},
		{"invalid future setting", `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"all","monitor_new_items":"future","season_folder":true,"search_missing":false}`, nil, 400, 0},
		{"missing folder setting", `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"all","monitor_new_items":"all","search_missing":false}`, nil, 400, 0},
		{"invalid search", `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"none","monitor_new_items":"none","season_folder":true,"search_missing":true}`, nil, 400, 0},
		{"extra field", `{"tvdb_id":123,"profile_id":3,"destination_id":5,"monitor":"all","monitor_new_items":"all","season_folder":true,"search_missing":false,"approved":true}`, nil, 400, 0},
		{"duplicate", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.managed = `[{"id":1,"title":"Fixture Series","tvdbId":123}]`
		}, 409, 4},
		{"incomplete duplicate check", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.managed = `[{"id":1,"title":"Unknown"}]`
		}, 502, 4},
		{"stale destination", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.roots = `[{"id":5,"path":"/private/path","accessible":false}]`
		}, 502, 3},
		{"missing profile", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.profiles = `[{"id":9,"name":"Other"}]`
		}, 502, 3},
		{"ambiguous candidate", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.lookup = `[{"title":"One","tvdbId":123},{"title":"Two","tvdbId":123}]`
		}, 502, 5},
		{"missing seasons", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.lookup = `[{"title":"Fixture","tvdbId":123,"seriesType":"standard"}]`
		}, 502, 5},
		{"repeated season", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.lookup = `[{"title":"Fixture","tvdbId":123,"seriesType":"standard","seasons":[{"seasonNumber":1},{"seasonNumber":1}]}]`
		}, 502, 5},
		{"wrong candidate", seriesPreviewBody, func(f *seriesPreviewFixture) {
			f.lookup = `[{"title":"Fixture","tvdbId":124,"seriesType":"standard","seasons":[]}]`
		}, 502, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			web, fixture := newSeriesPreviewFixture(t)
			if tc.change != nil {
				fixture.mu.Lock()
				tc.change(fixture)
				fixture.mu.Unlock()
			}
			rec := post(web, "/api/series-add/preview", tc.body, signIn(t, web))
			if rec.Code != tc.wantStatus || fixture.reads.Load() != tc.wantReads || fixture.writes.Load() != 0 {
				t.Fatalf("status=%d reads=%d writes=%d body=%s", rec.Code, fixture.reads.Load(), fixture.writes.Load(), rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "/private/") || strings.Contains(rec.Body.String(), "fake-key") {
				t.Fatal("error disclosed private service data")
			}
		})
	}
}

func TestSeriesPreviewChecksReportedVersionAndHidesStatus(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     string
		wantStatus int
		wantFlag   string
	}{
		{"different version", `{"appName":"Sonarr","version":"4.0.20.1","appData":"/private/config"}`, 200, `"reviewed_version":false`},
		{"wrong application", `{"appName":"Radarr","version":"4.0.19.2979","appData":"/private/config"}`, 200, `"reviewed_version":false`},
		{"missing application", `{"version":"4.0.19.2979","appData":"/private/config"}`, 200, `"reviewed_version":false`},
		{"missing version", `{"appName":"Sonarr","appData":"/private/config"}`, 502, ""},
		{"invalid status", `{"appName":`, 502, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			web, fixture := newSeriesPreviewFixture(t)
			fixture.mu.Lock()
			fixture.status = tc.status
			fixture.mu.Unlock()
			rec := post(web, "/api/series-add/preview", seriesPreviewBody, signIn(t, web))
			body := rec.Body.String()
			if rec.Code != tc.wantStatus || (tc.wantFlag != "" && !strings.Contains(body, tc.wantFlag)) ||
				strings.Contains(body, "/private/") || strings.Contains(body, "fake-key") || fixture.writes.Load() != 0 {
				t.Fatalf("unexpected status or privacy failure: %d %s", rec.Code, body)
			}
		})
	}
}

func TestSeriesAddDraftMatchesReviewedContract(t *testing.T) {
	for _, tc := range []struct {
		name, monitor, monitorNew string
		folder, search            bool
		want                      string
	}{
		{"monitor and search", "all", "all", true, true, `{"title":"Fixture Series","tvdbId":123,"qualityProfileId":3,"rootFolderPath":"/private/media","seriesType":"standard","seasonFolder":true,"monitored":true,"monitorNewItems":"all","tags":[],"addOptions":{"monitor":"all","searchForMissingEpisodes":true,"searchForCutoffUnmetEpisodes":false}}`},
		{"unmonitored", "none", "none", false, false, `{"title":"Fixture Series","tvdbId":123,"qualityProfileId":3,"rootFolderPath":"/private/media","seriesType":"standard","seasonFolder":false,"monitored":false,"monitorNewItems":"none","tags":[],"addOptions":{"monitor":"none","searchForMissingEpisodes":false,"searchForCutoffUnmetEpisodes":false}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := sonarr.SeriesAddCandidate{Title: " Fixture Series ", TVDBID: 123, SeriesType: "standard"}
			input := seriesAddInput{ProfileID: 3, Monitor: tc.monitor, MonitorNew: tc.monitorNew, SeasonFolder: &tc.folder, SearchMissing: &tc.search}
			draft := prepareSeriesAddRequest(item, input, "/private/media")
			got, err := json.Marshal(draft)
			if err != nil || string(got) != tc.want {
				t.Fatalf("unexpected draft: %s (%v)", got, err)
			}
		})
	}
}

func TestSeriesPreviewRechecksOptionsAfterTheyChange(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	cookie := signIn(t, web)
	if rec := post(web, "/api/series-add/options", `{}`, cookie); rec.Code != http.StatusOK {
		t.Fatalf("options failed: %d", rec.Code)
	}
	fixture.mu.Lock()
	fixture.roots = `[{"id":5,"path":"/private/media","accessible":false}]`
	fixture.mu.Unlock()
	if rec := post(web, "/api/series-add/preview", seriesPreviewBody, cookie); rec.Code != http.StatusBadGateway || fixture.writes.Load() != 0 {
		t.Fatalf("stale destination was accepted: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSeriesPreviewRequiresSessionAndRechecksAfterLogout(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	if rec := post(web, "/api/series-add/options", `{}`, nil); rec.Code != http.StatusUnauthorized || fixture.reads.Load() != 0 {
		t.Fatalf("unauthenticated options request: %d", rec.Code)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	fixture.mu.Lock()
	fixture.hook = func(req *http.Request) {
		if req.URL.Path == "/api/v3/series/lookup" {
			close(entered)
			<-release
		}
	}
	fixture.mu.Unlock()
	cookie := signIn(t, web)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- post(web, "/api/series-add/preview", seriesPreviewBody, cookie) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("lookup did not start")
	}
	logout := post(web, "/api/logout", `{}`, cookie)
	close(release)
	if logout.Code != http.StatusOK {
		t.Fatalf("logout failed: %d", logout.Code)
	}
	if rec := <-done; rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "Fixture") || fixture.writes.Load() != 0 {
		t.Fatalf("revoked session received preview: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSeriesPreviewRequiresLoopbackOriginAndToken(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	cookie := signIn(t, web)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/series-add/options", strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Origin", "http://attacker.invalid")
	req.Header.Set("X-Marmalade-Token", web.token)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	web.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || fixture.reads.Load() != 0 {
		t.Fatalf("cross-origin preview reached service: %d", rec.Code)
	}
}
