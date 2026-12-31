package sonarr

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/testutil/sonarrfixture"
)

func TestDisposableSonarrSeriesAddTransport(t *testing.T) {
	instance := sonarrfixture.Start(t)
	var root RootFolder
	code, err := instance.JSON(http.MethodPost, "/api/v3/rootfolder", map[string]string{"path": "/tv"}, &root)
	if err != nil || code != http.StatusCreated || root.Path != "/tv" || root.Accessible == nil || !*root.Accessible {
		t.Fatal("could not configure disposable media root")
	}
	client, err := New(config.Service{URL: instance.BaseURL, APIKey: config.Secret(instance.APIKey)}, httpclient.New(nil))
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
	request := SeriesAddRequest{
		Title: strings.TrimSpace(candidates[0].Title), TVDBID: publicTVDBID,
		QualityProfileID: profiles[0].ID, RootFolderPath: root.Path,
		SeriesType: candidates[0].SeriesType, Monitored: false, MonitorNewItems: "none",
		Tags: []int{}, AddOptions: SeriesAddRequestOptions{Monitor: "none"},
	}
	id, err := client.AddSeries(instance.Context, request)
	if err != nil || id <= 0 {
		t.Fatal("disposable transport add failed or has an unknown outcome; no retry attempted")
	}
	series, err := client.Series(instance.Context)
	if err != nil || len(series) != 1 || series[0].ID != id || series[0].TVDBID != publicTVDBID {
		t.Fatal("disposable transport add could not be read back")
	}
}
