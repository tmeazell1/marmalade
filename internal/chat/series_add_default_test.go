package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type seriesChatModel struct {
	t         *testing.T
	round     int
	turn      int
	ambiguous bool
	fail      bool
}

func (m *seriesChatModel) Complete(_ context.Context, req agent.Request) (agent.Message, error) {
	m.round++
	switch m.round {
	case 1:
		m.turn++
		found := false
		for _, tool := range req.Tools {
			found = found || tool.Name == "add_series"
		}
		if !found {
			m.t.Fatal("series capability not exposed")
		}
		return agent.Message{Role: "assistant", ToolCalls: []agent.ToolCall{{
			ID: fmt.Sprintf("lookup%d", m.turn), Name: "lookup_series_candidates", Arguments: json.RawMessage(`{"title":"Fixture Series","page":1}`),
		}}}, nil
	case 2:
		if !strings.Contains(req.Messages[len(req.Messages)-1].Content, `"tvdb_id":123`) {
			m.t.Fatal("candidate lookup result missing")
		}
		if m.ambiguous {
			return agent.Message{Role: "assistant", Content: "Which version did you mean?"}, nil
		}
		return agent.Message{Role: "assistant", ToolCalls: []agent.ToolCall{{
			ID: fmt.Sprintf("prepare%d", m.turn), Name: "add_series", Arguments: json.RawMessage(`{"tvdb_id":123}`),
		}}}, nil
	case 3:
		if m.fail {
			return agent.Message{}, errors.New("synthetic model failure")
		}
		return agent.Message{Role: "assistant", Content: "The series was added."}, nil
	}
	return agent.Message{}, fmt.Errorf("unexpected model request")
}

func chatSeriesFixture(t *testing.T) (*Web, *seriesPreviewFixture, *seriesChatModel) {
	t.Helper()
	web, fixture := newSeriesPreviewFixture(t)
	db := seriesProposalStore(t, web)
	fixture.profiles = `[{"id":3,"name":"Any"}]`
	fixture.roots = `[{"id":1,"path":"/private/media","accessible":true}]`
	var err error
	web, err = NewWebWithDefaultSeriesAdds(web, web.sonarr, web.redact)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.EnableDefaultSeriesAdds(context.Background(), web.seriesEndpointRef); err != nil {
		t.Fatal(err)
	}
	svc := config.Service{URL: fixture.url, APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
	registry, err := tools.New(config.Config{Sonarr: svc, Radarr: svc, Prowlarr: svc, Jellyfin: svc, SABnzbd: svc, QBittorrent: svc}, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	model := &seriesChatModel{t: t}
	assistant, err := agent.New(model, registry, agent.Limits{MaxToolRounds: 3, MaxCallsPerRound: 2, MaxOutputTokens: 200})
	if err != nil {
		t.Fatal(err)
	}
	web.session = assistant.NewSession()
	return web, fixture, model
}

func requestChatSeries(t *testing.T, web *Web, cookie *http.Cookie) string {
	t.Helper()
	rec := post(web, "/api/chat", `{"message":"add Fixture Series"}`, cookie)
	var response struct {
		Answer       string `json:"answer"`
		Confirmation struct {
			ID    string `json:"proposal_id"`
			Title string `json:"title"`
			Year  int    `json:"year"`
		} `json:"confirmation"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &response) != nil ||
		response.Confirmation.ID == "" || response.Confirmation.Title != "Fixture Series" || response.Confirmation.Year != 2024 ||
		strings.Contains(response.Answer, "was added") || strings.Contains(rec.Body.String(), "/private/") ||
		strings.Contains(rec.Body.String(), "fake-key") || strings.Contains(rec.Body.String(), `"tvdb_id"`) {
		t.Fatalf("invalid chat confirmation: %d %s", rec.Code, rec.Body.String())
	}
	return response.Confirmation.ID
}

func TestChatSeriesConfirmationAddsOnceWithDefaults(t *testing.T) {
	web, fixture, _ := chatSeriesFixture(t)
	fixture.writeHook = func(w http.ResponseWriter, req *http.Request) {
		var draft sonarr.SeriesAddRequest
		if err := json.NewDecoder(req.Body).Decode(&draft); err != nil || draft.TVDBID != 123 ||
			draft.QualityProfileID != 3 || draft.RootFolderPath != "/private/media" ||
			draft.AddOptions.Monitor != "all" || draft.MonitorNewItems != "all" ||
			!draft.SeasonFolder || !draft.AddOptions.SearchForMissingEpisodes || draft.AddOptions.SearchForCutoffUnmetEpisodes {
			t.Error("incorrect Sonarr defaults")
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
	owner, other := signIn(t, web), signIn(t, web)
	id := requestChatSeries(t, web, owner)
	if fixture.writes.Load() != 0 {
		t.Fatal("chat caused an unconfirmed write")
	}
	if rec := post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(id), other); rec.Code != http.StatusNotFound {
		t.Fatalf("other session confirmed: %d", rec.Code)
	}
	results := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(id), owner).Code }()
	}
	a, b := <-results, <-results
	if !((a == http.StatusOK && b == http.StatusConflict) || (b == http.StatusOK && a == http.StatusConflict)) || fixture.writes.Load() != 1 {
		t.Fatalf("expected one add: %d, %d, writes=%d", a, b, fixture.writes.Load())
	}
}

func TestChatSeriesCanBeAddedAgainAfterRemoval(t *testing.T) {
	web, fixture, model := chatSeriesFixture(t)
	fixture.writeHook = func(w http.ResponseWriter, req *http.Request) {
		var draft sonarr.SeriesAddRequest
		if err := json.NewDecoder(req.Body).Decode(&draft); err != nil {
			t.Error(err)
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
	first := requestChatSeries(t, web, cookie)
	if rec := post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(first), cookie); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"accepted"`) {
		t.Fatalf("first add failed: %d %s", rec.Code, rec.Body.String())
	}
	fixture.mu.Lock()
	fixture.managed = `[{"id":42,"title":"Fixture Series","tvdbId":123}]`
	fixture.mu.Unlock()
	model.round = 0
	rec := post(web, "/api/chat", `{"message":"add Fixture Series"}`, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "already in Sonarr") ||
		strings.Contains(rec.Body.String(), `"confirmation"`) || fixture.writes.Load() != 1 {
		t.Fatalf("existing series was not reported: %d %s", rec.Code, rec.Body.String())
	}
	fixture.mu.Lock()
	fixture.managed = `[]`
	fixture.mu.Unlock()
	model.round = 0
	second := requestChatSeries(t, web, cookie)
	if rec := post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(second), cookie); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"accepted"`) || fixture.writes.Load() != 2 {
		t.Fatalf("re-add after removal failed: %d %s writes=%d", rec.Code, rec.Body.String(), fixture.writes.Load())
	}
}

func TestChatSeriesReportsAlreadyPresentAtConfirmation(t *testing.T) {
	web, fixture, _ := chatSeriesFixture(t)
	cookie := signIn(t, web)
	id := requestChatSeries(t, web, cookie)
	fixture.mu.Lock()
	fixture.managed = `[{"id":42,"title":"Fixture Series","tvdbId":123}]`
	fixture.mu.Unlock()
	rec := post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(id), cookie)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"series_already_exists"`) ||
		!strings.Contains(rec.Body.String(), "already in Sonarr") || fixture.writes.Load() != 0 {
		t.Fatalf("existing series was not reported: %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatSeriesDoesNotAddWhenSonarrListIsIncomplete(t *testing.T) {
	web, fixture, _ := chatSeriesFixture(t)
	cookie := signIn(t, web)
	id := requestChatSeries(t, web, cookie)
	fixture.mu.Lock()
	fixture.managed = `[{"id":42,"title":"Fixture Series"}]`
	fixture.mu.Unlock()
	rec := post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(id), cookie)
	if rec.Code != http.StatusConflict || fixture.writes.Load() != 0 {
		t.Fatalf("incomplete Sonarr list allowed an add: %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatSeriesDefaultsAndModelFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*seriesPreviewFixture, *seriesChatModel)
		want string
	}{
		{"missing profile", func(f *seriesPreviewFixture, _ *seriesChatModel) { f.profiles = `[{"id":3,"name":"HD"}]` }, "Any quality profile is unavailable"},
		{"ambiguous profile", func(f *seriesPreviewFixture, _ *seriesChatModel) {
			f.profiles = `[{"id":3,"name":"Any"},{"id":4,"name":"any"}]`
		}, "Any quality profile is ambiguous"},
		{"missing destination", func(f *seriesPreviewFixture, _ *seriesChatModel) {
			f.roots = `[{"id":2,"path":"/private/media","accessible":true}]`
		}, "destination 1 is unavailable"},
		{"model failure", func(_ *seriesPreviewFixture, m *seriesChatModel) { m.fail = true }, "model request failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			web, fixture, model := chatSeriesFixture(t)
			tc.set(fixture, model)
			rec := post(web, "/api/chat", `{"message":"add Fixture Series"}`, signIn(t, web))
			if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), tc.want) ||
				strings.Contains(rec.Body.String(), `"confirmation"`) || fixture.writes.Load() != 0 {
				t.Fatalf("unexpected result: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestChatSeriesStaleCancelAndUnknown(t *testing.T) {
	for _, mode := range []string{"stale", "cancel", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			web, fixture, model := chatSeriesFixture(t)
			cookie := signIn(t, web)
			id := requestChatSeries(t, web, cookie)
			switch mode {
			case "stale":
				fixture.mu.Lock()
				fixture.profiles = `[{"id":3,"name":"Any"},{"id":4,"name":"Any"}]`
				fixture.mu.Unlock()
				if rec := post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(id), cookie); rec.Code != http.StatusConflict {
					t.Fatalf("stale defaults accepted: %d", rec.Code)
				}
			case "cancel":
				if rec := post(web, "/api/series-add/live-cancel", seriesDecisionBody(id), cookie); rec.Code != http.StatusOK {
					t.Fatalf("cancel failed: %d", rec.Code)
				}
				if rec := post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(id), cookie); rec.Code != http.StatusConflict {
					t.Fatalf("cancelled proposal accepted: %d", rec.Code)
				}
			case "unknown":
				fixture.writeHook = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "failed", http.StatusInternalServerError) }
				if rec := post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(id), cookie); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"unknown"`) {
					t.Fatalf("unknown not reported: %d %s", rec.Code, rec.Body.String())
				}
				if rec := post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(id), cookie); rec.Code != http.StatusConflict || fixture.writes.Load() != 1 {
					t.Fatalf("unknown retried: %d", rec.Code)
				}
				model.round = 0
				retry := requestChatSeries(t, web, cookie)
				if rec := post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(retry), cookie); rec.Code != http.StatusConflict || fixture.writes.Load() != 1 {
					t.Fatalf("new proposal retried an unknown outcome: %d", rec.Code)
				}
			}
		})
	}
}

func TestChatSeriesAmbiguousNeedsClarification(t *testing.T) {
	web, fixture, model := chatSeriesFixture(t)
	model.ambiguous = true
	rec := post(web, "/api/chat", `{"message":"add Fixture Series"}`, signIn(t, web))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Which version") ||
		strings.Contains(rec.Body.String(), `"confirmation"`) || fixture.writes.Load() != 0 {
		t.Fatalf("clarification failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatSeriesConfirmationRechecksSessionRevocation(t *testing.T) {
	web, fixture, _ := chatSeriesFixture(t)
	cookie := signIn(t, web)
	id := requestChatSeries(t, web, cookie)
	entered, release := make(chan struct{}), make(chan struct{})
	fixture.mu.Lock()
	fixture.hook = func(req *http.Request) {
		if req.URL.Path == "/api/v3/series/lookup" {
			close(entered)
			<-release
		}
	}
	fixture.mu.Unlock()
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- post(web, "/api/series-add/live-confirm-add", seriesDecisionBody(id), cookie) }()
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
	if rec := <-result; rec.Code != http.StatusUnauthorized || fixture.writes.Load() != 0 {
		t.Fatalf("revoked session sent add: %d writes=%d", rec.Code, fixture.writes.Load())
	}
}

func TestDefaultLiveSeriesAddSendsExplicitlyApprovedSearch(t *testing.T) {
	web, fixture := newSeriesPreviewFixture(t)
	db := seriesProposalStore(t, web)
	var err error
	web, err = NewWebWithDefaultSeriesAdds(web, web.sonarr, web.redact)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnableDefaultSeriesAdds(context.Background(), web.seriesEndpointRef); err != nil {
		t.Fatal(err)
	}
	fixture.writeHook = func(w http.ResponseWriter, req *http.Request) {
		var draft sonarr.SeriesAddRequest
		if err := json.NewDecoder(req.Body).Decode(&draft); err != nil || !draft.ValidForInitialAdd() ||
			!draft.AddOptions.SearchForMissingEpisodes || draft.AddOptions.SearchForCutoffUnmetEpisodes {
			t.Error("confirmed search settings were not sent")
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
	options := post(web, "/api/series-add/options", `{}`, cookie)
	if options.Code != http.StatusOK || !strings.Contains(options.Body.String(), `"live_enabled":true`) {
		t.Fatalf("default live additions unavailable: %d %s", options.Code, options.Body.String())
	}
	rec := post(web, "/api/series-add/live-propose", seriesPreviewBody, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"search_missing":true`) ||
		!strings.Contains(rec.Body.String(), "may start downloads") {
		t.Fatalf("live search proposal failed: %d %s", rec.Code, rec.Body.String())
	}
	var result struct {
		ID string `json:"proposal_id"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.ID == "" {
		t.Fatal("invalid live proposal")
	}
	if fixture.writes.Load() != 0 {
		t.Fatal("proposal triggered a write")
	}
	approveLiveSeries(t, web, cookie, result.ID)
	rec = post(web, "/api/series-add/live-dispatch", seriesDecisionBody(result.ID), cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"accepted"`) || fixture.writes.Load() != 1 {
		t.Fatalf("confirmed live add failed: %d %s", rec.Code, rec.Body.String())
	}
}
