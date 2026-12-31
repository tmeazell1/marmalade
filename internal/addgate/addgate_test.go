package addgate

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tmeazell1/marmalade/internal/clients/arr"
)

type volumes struct {
	list []arr.Volume
	err  error
}

func (v volumes) Volumes(context.Context) ([]arr.Volume, error) { return v.list, v.err }

func volume(path string, free, total int64) arr.Volume {
	return arr.Volume{Path: path, FreeSpace: &free, TotalSpace: &total}
}

func TestCheckStorage(t *testing.T) {
	const allow, low, unknown = "", "Not enough free space", "Could not check free space"
	noFree, noTotal := volume("/data", 1, 100), volume("/data", 50, 100)
	noFree.FreeSpace, noTotal.TotalSpace = nil, nil
	for _, tc := range []struct {
		name, destination, want string
		volumes                 volumes
	}{
		{"exactly three percent", "/data/tv", allow, volumes{list: []arr.Volume{volume("/data", 30, 1000)}}},
		{"just below", "/data/tv", "2.9% free", volumes{list: []arr.Volume{volume("/data", 29999, 1000000)}}},
		{"full", "/data/tv", low, volumes{list: []arr.Volume{volume("/data", 0, 1000)}}},
		{"root mount", "/tv", allow, volumes{list: []arr.Volume{volume("/", 500, 1000)}}},
		{"most specific mount wins", "/data/tv", low, volumes{list: []arr.Volume{volume("/", 900, 1000), volume("/data/", 1, 1000)}}},
		{"sibling prefix is not a match", "/database/tv", unknown, volumes{list: []arr.Volume{volume("/data", 500, 1000)}}},
		{"windows case and separators", `d:\Media\TV`, allow, volumes{list: []arr.Volume{volume(`D:\`, 500, 1000)}}},
		{"linux case differs", "/Data/tv", unknown, volumes{list: []arr.Volume{volume("/data", 500, 1000)}}},
		{"duplicate mounts", "/data/tv", unknown, volumes{list: []arr.Volume{volume("/data", 500, 1000), volume("/data/", 500, 1000)}}},
		{"no volumes", "/data/tv", unknown, volumes{}},
		{"missing free", "/data/tv", unknown, volumes{list: []arr.Volume{noFree}}},
		{"missing total", "/data/tv", unknown, volumes{list: []arr.Volume{noTotal}}},
		{"zero total", "/data/tv", unknown, volumes{list: []arr.Volume{volume("/data", 0, 0)}}},
		{"negative free", "/data/tv", unknown, volumes{list: []arr.Volume{volume("/data", -1, 100)}}},
		{"free above total", "/data/tv", unknown, volumes{list: []arr.Volume{volume("/data", 101, 100)}}},
		{"read error", "/data/tv", unknown, volumes{err: errors.New("/secret/path failed")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckStorage(context.Background(), tc.volumes, tc.destination, DefaultMinFreePercent)
			if tc.want == allow {
				if err != nil {
					t.Fatalf("blocked: %v", err)
				}
				return
			}
			var blocked *Blocked
			if !errors.As(err, &blocked) || !strings.Contains(blocked.Reason, tc.want) ||
				strings.Contains(blocked.Reason, "/data") || strings.Contains(blocked.Reason, "/secret") {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestHousehold(t *testing.T) {
	household, err := NewHousehold([]string{"Alex", "Mary Jo"})
	if err != nil {
		t.Fatal(err)
	}
	if label, ok := household.TagLabel("Mary Jo"); !ok || label != "added-by-mary-jo" {
		t.Fatalf("unexpected label %q", label)
	}
	if _, ok := household.TagLabel("alex"); ok {
		t.Fatal("unconfigured spelling was accepted")
	}
	for _, names := range [][]string{{"Alex", "alex!"}, {"***"}, {"Al\nex"}, {strings.Repeat("a", 41)}} {
		if _, err := NewHousehold(names); err == nil {
			t.Errorf("accepted %q", names)
		}
	}
}
