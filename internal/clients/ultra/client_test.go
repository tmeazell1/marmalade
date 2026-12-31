package ultra

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

const quota = `{"Storage Info":{"free_storage_gb":462,"total_storage_unit":"G","total_storage_value":5588,"used_storage_unit":"G","used_storage_value":5126}}`

func TestQuotaReadsAndCachesOnlySuccess(t *testing.T) {
	var calls, status atomic.Int32
	status.Store(http.StatusTooManyRequests)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/ultra-api/get-diskquota" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer fake-token" {
			t.Error("unexpected request")
		}
		w.WriteHeader(int(status.Load()))
		_, _ = io.WriteString(w, quota)
	}))
	defer server.Close()
	client, err := New(config.Service{URL: server.URL + "/ultra-api/", APIKey: "fake-token"}, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	client.now = func() time.Time { return now }
	if _, _, err := client.Quota(context.Background()); err == nil || calls.Load() != 1 {
		t.Fatalf("failure was retried or ignored: %v calls=%d", err, calls.Load())
	}
	status.Store(http.StatusOK)
	for range 2 {
		free, total, err := client.Quota(context.Background())
		if err != nil || free != 462<<30 || total != 5588<<30 {
			t.Fatalf("unexpected quota %d/%d: %v", free, total, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("reading was not cached: %d", calls.Load())
	}
	now = now.Add(cacheFor)
	status.Store(http.StatusInternalServerError)
	if _, _, err := client.Quota(context.Background()); err == nil {
		t.Fatal("expired reading was reused after a failure")
	}
}

func TestParseQuota(t *testing.T) {
	free, total, err := parseQuota([]byte(`{"Storage Info":{"used_storage_value":7000,"used_storage_unit":"G","total_storage_value":6,"total_storage_unit":"T"}}`))
	if err != nil || total != 6<<40 || free != 0 {
		t.Fatalf("over-quota terabyte reading: %d/%d %v", free, total, err)
	}
	for _, body := range []string{
		``, `{}`, `{"error":"failed"}`,
		`{"Storage Info":{"used_storage_value":1,"used_storage_unit":"G","total_storage_value":0,"total_storage_unit":"G"}}`,
		`{"Storage Info":{"used_storage_unit":"G","total_storage_value":5,"total_storage_unit":"G"}}`,
		`{"Storage Info":{"used_storage_value":1,"used_storage_unit":"*","total_storage_value":5,"total_storage_unit":"G"}}`,
	} {
		if _, _, err := parseQuota([]byte(body)); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
}

func TestNewRequiresSecureTransport(t *testing.T) {
	for _, service := range []config.Service{
		{URL: "http://name.host.usbx.me/ultra-api", APIKey: "fake-token"},
		{URL: "https://name.host.usbx.me/ultra-api"},
	} {
		if _, err := New(service, httpclient.New(nil)); err == nil {
			t.Errorf("accepted %q", service.URL)
		}
	}
}
