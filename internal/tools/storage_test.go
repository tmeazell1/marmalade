package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/addgate"
)

type stubQuota struct {
	free, total int64
	err         error
}

func (s stubQuota) Quota(context.Context) (int64, int64, error) { return s.free, s.total, s.err }

func TestStorageSpace(t *testing.T) {
	for _, tc := range []struct {
		name  string
		quota addgate.QuotaReader
		want  []string
	}{
		{"below the floor", stubQuota{free: 2 << 30, total: 100 << 30}, []string{`"status":"complete"`, `"free_percent":2`, `"additions_blocked":true`, `"gib_left_before_additions_stop":0`}},
		{"unreadable", stubQuota{err: errors.New("private detail")}, []string{`"status":"failed"`, "unknown"}},
		{"not configured", nil, []string{`"status":"unsupported"`, "not set up"}},
	} {
		registry := &Registry{quota: tc.quota, minFreePercent: 3, redact: func(s string) string { return s }, ceiling: TierRead, entries: map[string]registered{}}
		if err := registry.register(); err != nil {
			t.Fatal(err)
		}
		raw, err := registry.Execute(context.Background(), Admin, "get_storage_space", json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(string(raw), want) {
				t.Errorf("%s: missing %q in %s", tc.name, want, raw)
			}
		}
		if strings.Contains(string(raw), "private detail") || strings.Contains(string(raw), "free_gib") != (tc.name == "below the floor") {
			t.Errorf("%s: unexpected content %s", tc.name, raw)
		}
	}
}
