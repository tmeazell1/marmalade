package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type titleModel struct {
	t     *testing.T
	calls int
}

func (m *titleModel) Complete(_ context.Context, req agent.Request) (agent.Message, error) {
	m.calls++
	switch m.calls {
	case 1:
		return agent.Message{Role: "assistant", ToolCalls: []agent.ToolCall{{
			ID: "search", Name: "search_titles", Arguments: json.RawMessage(`{"media_type":"series","title":"Fake Series","page":1}`),
		}}}, nil
	case 2:
		evidence := req.Messages[len(req.Messages)-1]
		if evidence.Role != "tool" || !strings.Contains(evidence.Content, `"id":"3"`) {
			m.t.Fatalf("title-search evidence not provided: %+v", evidence)
		}
		return agent.Message{Role: "assistant", ToolCalls: []agent.ToolCall{{
			ID: "season", Name: "get_season_episodes", Arguments: json.RawMessage(`{"service":"sonarr","series_id":"3","season":5,"page":1}`),
		}}}, nil
	case 3:
		evidence := req.Messages[len(req.Messages)-1]
		if evidence.Role != "tool" || !strings.Contains(evidence.Content, `"episodes_with_files":1`) {
			m.t.Fatalf("season evidence not provided: %+v", evidence)
		}
		return agent.Message{Role: "assistant", Content: "Sonarr reports one season 5 episode with a file."}, nil
	default:
		return agent.Message{}, fmt.Errorf("unexpected model request")
	}
}

func TestTitleToSeasonInvestigation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("unexpected write request")
		}
		switch r.URL.Path {
		case "/sonarr/api/v3/series":
			_, _ = fmt.Fprint(w, `[{"id":3,"title":"Fake Series","tvdbId":123}]`)
		case "/jellyfin/Items":
			_, _ = fmt.Fprint(w, `{"Items":[],"TotalRecordCount":0,"StartIndex":0}`)
		case "/sonarr/api/v3/episode":
			if r.URL.Query().Get("seriesId") != "3" {
				t.Error("incorrect Sonarr series ID")
			}
			_, _ = fmt.Fprint(w, `[{"id":1,"seasonNumber":1,"episodeNumber":1,"hasFile":true},{"id":2,"seasonNumber":5,"episodeNumber":1,"hasFile":true}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	svc := config.Service{URL: server.URL + "/sonarr", APIKey: "fake-key", Username: "fake-user", Password: "fake-password"}
	jellyfin := svc
	jellyfin.URL = server.URL + "/jellyfin"
	registry, err := tools.New(config.Config{Sonarr: svc, Radarr: svc, Prowlarr: svc, Jellyfin: jellyfin, SABnzbd: svc, QBittorrent: svc}, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	model := &titleModel{t: t}
	assistant, err := agent.New(model, registry, agent.Limits{MaxToolRounds: 3, MaxCallsPerRound: 3, MaxOutputTokens: 200})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := assistant.Run(context.Background(), tools.Admin, "Do I have season 5 of Fake Series?")
	if err != nil || model.calls != 3 || !strings.Contains(answer, "one season 5 episode") {
		t.Fatalf("investigation failed: %q, calls=%d, error=%v", answer, model.calls, err)
	}
}
