package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
	"github.com/tmeazell1/marmalade/internal/testutil/sonarrfixture"
)

func TestDisposableSonarrSeriesAddLiveWorkflow(t *testing.T) {
	instance := sonarrfixture.Start(t)
	var root sonarr.RootFolder
	code, err := instance.JSON(http.MethodPost, "/api/v3/rootfolder", map[string]string{"path": "/tv"}, &root)
	if err != nil || code != http.StatusCreated || root.ID <= 0 {
		t.Fatal("could not configure disposable destination")
	}
	service := config.Service{URL: instance.BaseURL, APIKey: config.Secret(instance.APIKey)}
	client, err := sonarr.New(service, httpclient.New(nil))
	if err != nil {
		t.Fatal("could not initialize disposable Sonarr client")
	}
	profiles, err := client.QualityProfiles(instance.Context)
	if err != nil || len(profiles) == 0 {
		t.Fatal("disposable profiles unavailable")
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	web := newTestWeb(t, &fakeSession{})
	web.approvals = db
	web, err = NewWebWithDefaultSeriesAdds(web, client, (config.Config{Sonarr: service}).Redactor())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnableDefaultSeriesAdds(context.Background(), web.seriesEndpointRef); err != nil {
		t.Fatal(err)
	}
	cookie := signIn(t, web)
	body := fmt.Sprintf(`{"tvdb_id":81189,"profile_id":%d,"destination_id":%d,"monitor":"all","monitor_new_items":"all","season_folder":true,"search_missing":true}`, profiles[0].ID, root.ID)
	rec := post(web, "/api/series-add/live-propose", body, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("disposable live proposal failed: %d %s", rec.Code, rec.Body.String())
	}
	var result struct {
		ID string `json:"proposal_id"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.ID == "" {
		t.Fatal("invalid disposable proposal")
	}
	approveLiveSeries(t, web, cookie, result.ID)
	rec = post(web, "/api/series-add/live-dispatch", seriesDecisionBody(result.ID), cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"accepted"`) {
		t.Fatalf("disposable dispatch failed or is unknown; do not retry: %d %s", rec.Code, rec.Body.String())
	}
	series, err := client.Series(instance.Context)
	if err != nil || len(series) != 1 || series[0].TVDBID != 81189 {
		t.Fatal("disposable live addition could not be read back")
	}
}
