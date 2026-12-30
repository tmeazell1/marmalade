package chat

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
)

func TestPreviewServerErrorsAreSpecificAndDoNotExposeRawData(t *testing.T) {
	const id = "12345678123412341234123456789abc"
	for _, tc := range []struct {
		name       string
		serverInfo string
		want       string
	}{
		{"version", `{"Id":"99999999999999999999999999999999","ServerName":"Synthetic","Version":"private-version"}`, "Jellyfin version is unsupported; preview supports versions 10.10.7 and 10.11.11"},
		{"identity", `{"Id":"private-identity","ServerName":"Synthetic","Version":"10.10.7"}`, "Jellyfin server identity is missing or invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected write: %s", r.Method)
					http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
					return
				}
				switch r.URL.Path {
				case "/System/Info":
					_, _ = fmt.Fprint(w, tc.serverInfo)
				case "/Items":
					_, _ = fmt.Fprintf(w, `{"Items":[{"Id":"%s","Type":"Episode","SeriesId":"abcdefababcdefabcdefabcdefabcdef","ParentIndexNumber":2,"IndexNumber":3}],"TotalRecordCount":1,"StartIndex":0}`, id)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client, err := jellyfin.New(config.Service{URL: server.URL, APIKey: "fake-key"}, httpclient.New(nil))
			if err != nil {
				t.Fatal(err)
			}
			approvals, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = approvals.Close() }()
			web, err := NewWebWithApprovals(&fakeSession{}, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8787}, testPassword, approvals, client)
			if err != nil {
				t.Fatal(err)
			}
			rec := post(web, "/api/approval/propose", `{"item_id":"`+id+`"}`, signIn(t, web))
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), tc.want) || strings.Contains(rec.Body.String(), "private-") {
				t.Fatalf("unexpected preview error: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}
