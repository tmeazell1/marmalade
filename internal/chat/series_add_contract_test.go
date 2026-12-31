package chat

import (
	"net/http"
	"testing"

	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/testutil/sonarrfixture"
)

// This opt-in test creates its own isolated container; it never accepts a service URL.
func TestDisposableSonarrSeriesAddContract(t *testing.T) {
	instance := sonarrfixture.Start(t)
	if sonarrfixture.Version != reviewedSonarrVersion {
		t.Fatal("fixture and preview reviewed versions differ")
	}

	var root sonarr.RootFolder
	code, err := instance.JSON(http.MethodPost, "/api/v3/rootfolder",
		map[string]string{"path": "/tv"}, &root)
	if err != nil || code != http.StatusCreated || root.Path != "/tv" || root.Accessible == nil || !*root.Accessible {
		t.Fatal("could not configure disposable media root")
	}

	client, err := sonarr.New(config.Service{URL: instance.BaseURL, APIKey: config.Secret(instance.APIKey)}, httpclient.New(nil))
	if err != nil {
		t.Fatal("could not initialize disposable Sonarr client")
	}
	profiles, err := client.QualityProfiles(instance.Context)
	if err != nil || len(profiles) == 0 || profiles[0].ID <= 0 {
		t.Fatal("disposable Sonarr quality profiles are unavailable")
	}
	const publicTVDBID = 81189
	candidates, err := client.LookupSeriesByTVDBID(instance.Context, publicTVDBID)
	if err != nil || len(candidates) != 1 || candidates[0].TVDBID != publicTVDBID || candidates[0].Title == "" {
		t.Fatal("public catalog fixture lookup failed or was ambiguous")
	}
	folder, search := false, false
	input := seriesAddInput{ProfileID: profiles[0].ID, Monitor: "none", MonitorNew: "none", SeasonFolder: &folder, SearchMissing: &search}
	draft := prepareSeriesAddRequest(candidates[0], input, root.Path)
	var created struct {
		ID               int    `json:"id"`
		TVDBID           int    `json:"tvdbId"`
		QualityProfileID int    `json:"qualityProfileId"`
		RootFolderPath   string `json:"rootFolderPath"`
		SeriesType       string `json:"seriesType"`
		Monitored        bool   `json:"monitored"`
		MonitorNewItems  string `json:"monitorNewItems"`
		SeasonFolder     bool   `json:"seasonFolder"`
	}
	code, err = instance.JSON(http.MethodPost, "/api/v3/series", draft, &created)
	if err != nil || code != http.StatusCreated {
		t.Fatal("disposable add failed or has an unknown outcome; no retry attempted")
	}
	if created.ID <= 0 || created.TVDBID != publicTVDBID || created.QualityProfileID != input.ProfileID ||
		created.RootFolderPath != root.Path || created.SeriesType != draft.SeriesType || created.Monitored ||
		created.MonitorNewItems != "none" || created.SeasonFolder {
		t.Fatal("disposable add response did not match the selected settings")
	}
	series, err := client.Series(instance.Context)
	if err != nil || len(series) != 1 || series[0].ID != created.ID || series[0].TVDBID != publicTVDBID {
		t.Fatal("disposable add could not be read back")
	}
	code, err = instance.JSON(http.MethodPost, "/api/v3/series", draft, nil)
	if err != nil || code != http.StatusBadRequest {
		t.Fatal("disposable Sonarr did not reject the sequential duplicate")
	}
	series, err = client.Series(instance.Context)
	if err != nil || len(series) != 1 || series[0].ID != created.ID {
		t.Fatal("disposable Sonarr did not retain exactly one series after the duplicate")
	}
}
