package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/finding"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
)

func TestNtfySendsOnlyGenericStatus(t *testing.T) {
	var body, priority, path string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body, priority, path = string(data), r.Header.Get("Priority"), r.URL.Path
	}))
	defer server.Close()
	client := httpclient.New(nil)
	client.HTTP = server.Client()
	n, err := NewNtfy(server.URL+"/test-topic", client)
	if err != nil {
		t.Fatal(err)
	}
	f := finding.Finding{Scope: "failed:sabnzbd", Source: "sabnzbd", Severity: finding.Warning, Title: "Private Show", Detail: "/private/path", DedupeKey: "secret-id"}
	down := finding.Finding{Scope: "reachability:sonarr", Source: "sonarr", Severity: finding.Critical}
	if err := n.Notify(context.Background(), []store.Event{{Kind: store.New, Finding: f}, {Kind: store.New, Finding: f}, {Kind: store.New, Finding: down}}); err != nil {
		t.Fatal(err)
	}
	want := "new: critical service unreachable (sonarr)\nnew: warning failed download (sabnzbd) x2"
	if body != want || priority != "high" || path != "/test-topic" {
		t.Fatalf("posted %q priority %q path %q", body, priority, path)
	}
	if strings.Contains(body, "Private") || strings.Contains(body, "secret") {
		t.Fatal("private details were sent")
	}
}

func TestNtfyRejectsUnsafeTopics(t *testing.T) {
	for _, topic := range []string{"", "a/b", "http://ntfy.example.com/topic", "https://user@ntfy.example.com/topic", "https://ntfy.example.com/a/b"} {
		if _, err := NewNtfy(topic, httpclient.New(nil)); err == nil {
			t.Errorf("accepted %q", topic)
		}
	}
}
