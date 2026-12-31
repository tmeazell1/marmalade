package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/addgate"
	"github.com/tmeazell1/marmalade/internal/clients/arr"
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
	household, err := addgate.NewHousehold([]string{"Contract Tester"})
	if err != nil {
		t.Fatal(err)
	}
	web = web.WithSeriesAddPolicy(0, household)
	cookie := signIn(t, web)
	body := fmt.Sprintf(`{"tvdb_id":81189,"profile_id":%d,"destination_id":%d,"monitor":"all","monitor_new_items":"all","season_folder":true,"search_missing":true}`, profiles[0].ID, root.ID)
	rec := post(web, "/api/series-add/live-propose", body, cookie)
	// Sonarr in a container reports no disk for a destination without series, so the gate fails closed.
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Could not check free space") {
		t.Fatalf("unreported destination was not blocked: %d %s", rec.Code, rec.Body.String())
	}
	var seeded any
	code, err = instance.JSON(http.MethodPost, "/api/v3/series", map[string]any{
		"title": "Seed Series", "tvdbId": 121361, "qualityProfileId": profiles[0].ID, "rootFolderPath": "/tv", "monitored": false,
	}, &seeded)
	if err != nil || code != http.StatusCreated {
		t.Fatal("could not seed the disposable library")
	}
	rec = post(web, "/api/series-add/live-propose", body, cookie)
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
	rec = post(web, "/api/series-add/live-dispatch", `{"proposal_id":"`+result.ID+`","requester":"Contract Tester"}`, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"accepted"`) {
		t.Fatalf("disposable dispatch failed or is unknown; do not retry: %d %s", rec.Code, rec.Body.String())
	}
	series, err := client.Series(instance.Context)
	if err != nil || len(series) != 2 || !slices.ContainsFunc(series, func(s sonarr.Series) bool { return s.TVDBID == 81189 }) {
		t.Fatal("disposable live addition could not be read back")
	}
	var tags []arr.Tag
	var added []struct {
		TVDBID int   `json:"tvdbId"`
		Tags   []int `json:"tags"`
	}
	if code, err := instance.JSON(http.MethodGet, "/api/v3/tag", nil, &tags); err != nil || code != http.StatusOK ||
		len(tags) != 1 || tags[0].Label != "added-by-contract-tester" {
		t.Fatalf("requester tag was not created: %v", tags)
	}
	if code, err := instance.JSON(http.MethodGet, "/api/v3/series?tvdbId=81189", nil, &added); err != nil || code != http.StatusOK ||
		len(added) != 1 || added[0].TVDBID != 81189 || len(added[0].Tags) != 1 || added[0].Tags[0] != tags[0].ID {
		t.Fatalf("series does not carry the requester tag: %v", added)
	}
}
