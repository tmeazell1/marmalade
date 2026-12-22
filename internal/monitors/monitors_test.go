package monitors

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/obs"
	"github.com/tmeazell1/marmalade/internal/services"
)

func healthyRoutes() map[string]string {
	emptyQueue := `{"page":1,"pageSize":200,"totalRecords":0,"records":[]}`
	disk := `[{"path":"/data","freeSpace":500,"totalSpace":1000}]`
	return map[string]string{
		"/sonarr/api/v3/system/status":   `{"version":"1"}`,
		"/sonarr/api/v3/health":          `[]`,
		"/sonarr/api/v3/queue":           emptyQueue,
		"/sonarr/api/v3/diskspace":       disk,
		"/radarr/api/v3/system/status":   `{"version":"1"}`,
		"/radarr/api/v3/health":          `[]`,
		"/radarr/api/v3/queue":           emptyQueue,
		"/radarr/api/v3/diskspace":       disk,
		"/prowlarr/api/v1/health":        `[]`,
		"/prowlarr/api/v1/indexerstatus": `[]`,
		"/prowlarr/api/v1/indexer":       `[]`,
		"/jellyfin/System/Info":          `{"Version":"1"}`,
		"/sabnzbd/api?queue":             `{"queue":{"status":"Idle","noofslots_total":0,"slots":[]}}`,
		"/sabnzbd/api?history":           `{"history":{"noofslots":0,"slots":[]}}`,
		"/qbit/api/v2/auth/login":        `Ok.`,
		"/qbit/api/v2/app/version":       `v1`,
		"/qbit/api/v2/torrents/info":     `[]`,
	}
}

func testClients(t *testing.T, routes map[string]string) services.Clients {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		if key == "/sabnzbd/api" {
			key += "?" + r.URL.Query().Get("mode")
		}
		body, ok := routes[key]
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	service := func(name string) config.Service {
		return config.Service{URL: server.URL + "/" + name, APIKey: "k", Username: "u", Password: "p"}
	}
	client := httpclient.New(nil)
	client.Retries = 0
	clients, err := services.New(config.Config{
		Sonarr: service("sonarr"), Radarr: service("radarr"), Prowlarr: service("prowlarr"),
		Jellyfin: service("jellyfin"), SABnzbd: service("sabnzbd"), QBittorrent: service("qbit"),
	}, client)
	if err != nil {
		t.Fatal(err)
	}
	return clients
}

type memoryTracker map[string]struct {
	value string
	since time.Time
}

func (m memoryTracker) Since(_ context.Context, key, value string, now time.Time, _ time.Duration) (time.Time, error) {
	sample, ok := m[key]
	if !ok || sample.value != value {
		sample.value, sample.since = value, now
		m[key] = sample
	}
	return sample.since, nil
}

func keys(result Result) []string {
	var keys []string
	for _, f := range result.Findings {
		keys = append(keys, f.DedupeKey)
	}
	slices.Sort(keys)
	return keys
}

func TestHealthyStackCompletesEveryScope(t *testing.T) {
	result := Run(context.Background(), testClients(t, healthyRoutes()), Options{Tracker: memoryTracker{}, StallAfter: 15 * time.Minute})
	if len(result.Findings) != 0 || len(result.Errors) != 0 || result.Status() != obs.Complete {
		t.Fatalf("unexpected findings %v errors %v status %s", keys(result), result.Errors, result.Status())
	}
	for _, scope := range []string{"reachability:jellyfin", "health:sonarr", "queue:radarr", "stalled:sonarr", "stalled:sabnzbd",
		"stalled:qbittorrent", "failed:sabnzbd", "failed:qbittorrent", "indexers:prowlarr", "disk"} {
		if !slices.Contains(result.Completed, scope) {
			t.Errorf("scope %q not completed", scope)
		}
	}
}

func TestExpiredRunIsATimeoutNotAnOutage(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	result := Run(ctx, testClients(t, healthyRoutes()), Options{})
	if result.Status() != obs.Timeout || len(result.Findings) != 0 || len(result.Completed) != 0 {
		t.Fatalf("expired run: status %s findings %v completed %v", result.Status(), keys(result), result.Completed)
	}
}

func TestTruncatedHistoryIsPartialAndNotResolvable(t *testing.T) {
	routes := healthyRoutes()
	routes["/sabnzbd/api?history"] = `{"history":{"noofslots":5000,"slots":[{"nzo_id":"a","name":"Fake","status":"Completed"}]}}`
	result := Run(context.Background(), testClients(t, routes), Options{})
	if result.Status() != obs.Partial || slices.Contains(result.Completed, "failed:sabnzbd") {
		t.Fatalf("truncated history looked complete: %s %v", result.Status(), result.Completed)
	}
	var found bool
	for _, f := range result.Failures {
		found = found || (f.Check == "failed:sabnzbd" && f.Status == obs.Partial)
	}
	if !found {
		t.Fatalf("truncation was not recorded: %+v", result.Failures)
	}
}

func TestFaultsAreReportedAndOutagesLeaveScopesOpen(t *testing.T) {
	routes := healthyRoutes()
	delete(routes, "/radarr/api/v3/system/status")
	routes["/sabnzbd/api?history"] = `{"history":{"noofslots":2,"slots":[{"nzo_id":"a","name":"Fake A","status":"Failed","fail_message":"par2"},{"nzo_id":"b","name":"Fake B","status":"Completed"}]}}`
	routes["/qbit/api/v2/torrents/info"] = `[{"hash":"ABC","name":"Fake C","state":"stalledDL","progress":0.5},{"hash":"DEF","name":"Fake D","state":"error"},{"hash":"123","name":"Paused","state":"pausedDL","progress":0.1}]`
	// Two episodes of one season pack, also tracked by qBittorrent, produce one import finding and no second stall.
	routes["/sonarr/api/v3/queue"] = `{"page":1,"pageSize":200,"totalRecords":3,"records":[
		{"id":1,"downloadId":"abc","title":"Pack","status":"downloading","sizeleft":10,"trackedDownloadState":"importBlocked"},
		{"id":2,"downloadId":"abc","title":"Pack","status":"downloading","sizeleft":10,"trackedDownloadState":"importBlocked"},
		{"id":3,"downloadId":"zzz","title":"Waiting","status":"completed","trackedDownloadState":"importPending"}]}`
	routes["/sonarr/api/v3/health"] = `[{"source":"IndexerCheck","type":"error","message":"broken"},{"source":"Update","type":"notice","message":"x"}]`
	routes["/prowlarr/api/v1/indexerstatus"] = `[{"indexerId":4,"disabledTill":"2999-01-01T00:00:00Z"},{"indexerId":5,"disabledTill":"2000-01-01T00:00:00Z"}]`
	routes["/prowlarr/api/v1/indexer"] = `[{"id":4,"name":"Fake Indexer"}]`
	routes["/sonarr/api/v3/diskspace"] = `[{"path":"/data","freeSpace":30,"totalSpace":1000}]`

	clients, tracker := testClients(t, routes), memoryTracker{}
	opts := Options{Tracker: tracker, StallAfter: 15 * time.Minute, Now: time.Now()}
	first := Run(context.Background(), clients, opts)
	want := []string{"disk|/data", "failed:qbittorrent|DEF", "failed:sabnzbd|a", "health:sonarr|IndexerCheck",
		"indexers:prowlarr|4", "queue:sonarr|abc", "reachability:radarr|unreachable"}
	if !slices.Equal(keys(first), want) {
		t.Fatalf("first run findings = %v", keys(first))
	}
	if first.Status() != obs.Partial || len(first.Failures) == 0 || first.Failures[0].Check != "reachability:radarr" || first.Failures[0].Status != obs.Failed {
		t.Fatalf("an outage must be a partial run: %s %+v", first.Status(), first.Failures)
	}
	for _, scope := range first.Completed {
		if strings.HasSuffix(scope, ":radarr") && scope != "reachability:radarr" || scope == "disk" {
			t.Errorf("scope %q cannot be complete while Radarr is down", scope)
		}
	}

	opts.Now = opts.Now.Add(15 * time.Minute)
	second := keys(Run(context.Background(), clients, opts))
	for _, key := range []string{"stalled:qbittorrent|ABC", "queue:sonarr|zzz"} {
		if !slices.Contains(second, key) {
			t.Errorf("persisting problem %q not reported: %v", key, second)
		}
	}
	if slices.Contains(second, "stalled:sonarr|abc") {
		t.Error("download client stall reported twice")
	}
}
