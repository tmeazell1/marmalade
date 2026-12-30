package approval

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestBuildEpisodeRefreshPreviewIsFixedAndSafe(t *testing.T) {
	preview, targetRef, err := BuildEpisodeRefreshPreview(
		ServerIdentity{ID: "99999999-9999-9999-9999-999999999999", Name: "Synthetic", Version: SupportedJellyfinVersion},
		EpisodeIdentity{
			ID:             "12345678-1234-1234-1234-123456789abc",
			Name:           "Synthetic episode",
			Type:           "Episode",
			SeriesID:       "abcdefab-abcd-abcd-abcd-abcdefabcdef",
			SeasonNumber:   2,
			EpisodeNumber:  3,
			PresentSeason:  true,
			PresentEpisode: true,
		})
	if err != nil {
		t.Fatal(err)
	}
	if targetRef != "jellyfin:99999999-9999-9999-9999-999999999999:episode:12345678-1234-1234-1234-123456789abc" {
		t.Fatalf("targetRef = %q", targetRef)
	}
	if preview.Action != EpisodeMetadataRefreshAction ||
		preview.Query.MetadataRefreshMode != "Default" ||
		preview.Query.ImageRefreshMode != "None" ||
		preview.Undo {
		t.Fatalf("preview is not the fixed conservative proposal: %+v", preview)
	}
	raw, err := json.Marshal(preview)
	if err != nil || !json.Valid(raw) {
		t.Fatalf("preview did not encode as JSON: %v", err)
	}
}

func TestBuildEpisodeRefreshPreviewRejectsUnsupportedOrAmbiguousTarget(t *testing.T) {
	validServer := ServerIdentity{ID: "99999999-9999-9999-9999-999999999999", Name: "Synthetic", Version: SupportedJellyfinVersion}
	validEpisode := EpisodeIdentity{
		ID:             "12345678-1234-1234-1234-123456789abc",
		Type:           "Episode",
		SeriesID:       "abcdefab-abcd-abcd-abcd-abcdefabcdef",
		SeasonNumber:   2,
		EpisodeNumber:  3,
		PresentSeason:  true,
		PresentEpisode: true,
	}

	cases := []struct {
		name    string
		server  ServerIdentity
		episode EpisodeIdentity
		want    error
	}{
		{"unsupported version", ServerIdentity{ID: "99999999-9999-9999-9999-999999999999", Name: "Synthetic", Version: "10.9.0"}, validEpisode, ErrUnsupportedVersion},
		{"unreviewed adjacent version", ServerIdentity{ID: validServer.ID, Name: "Synthetic", Version: "10.11.12"}, validEpisode, ErrUnsupportedVersion},
		{"unreviewed build suffix", ServerIdentity{ID: validServer.ID, Name: "Synthetic", Version: "10.11.11-custom"}, validEpisode, ErrUnsupportedVersion},
		{"missing server id", ServerIdentity{Name: "Synthetic", Version: SupportedJellyfinVersion}, validEpisode, ErrInvalidServerIdentity},
		{"missing server name", ServerIdentity{ID: validServer.ID, Version: SupportedJellyfinVersion}, validEpisode, ErrInvalidServerIdentity},
		{"invalid episode id", validServer, EpisodeIdentity{ID: "title", Type: "Episode", SeriesID: validEpisode.SeriesID, SeasonNumber: 2, EpisodeNumber: 3, PresentSeason: true, PresentEpisode: true}, ErrInvalidEpisode},
		{"missing episode number", validServer, EpisodeIdentity{ID: validEpisode.ID, Type: "Episode", SeriesID: validEpisode.SeriesID, SeasonNumber: 2, PresentSeason: true}, ErrInvalidEpisode},
		{"missing season", validServer, EpisodeIdentity{ID: validEpisode.ID, Type: "Episode", SeriesID: validEpisode.SeriesID, EpisodeNumber: 3, PresentEpisode: true}, ErrInvalidEpisode},
		{"reject non episode type", validServer, EpisodeIdentity{ID: validEpisode.ID, Type: "Movie", SeriesID: validEpisode.SeriesID, SeasonNumber: 2, EpisodeNumber: 3, PresentSeason: true, PresentEpisode: true}, ErrInvalidEpisode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := BuildEpisodeRefreshPreview(tc.server, tc.episode)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestPreviewAccepts101111AndPreservesVersion(t *testing.T) {
	preview, _, err := BuildEpisodeRefreshPreview(
		ServerIdentity{ID: "99999999999999999999999999999999", Name: "Synthetic", Version: PreviewJellyfinVersion},
		EpisodeIdentity{ID: "12345678123412341234123456789abc", Type: "Episode",
			SeriesID: "abcdefababcdefabcdefabcdefabcdef", SeasonNumber: 1, EpisodeNumber: 1,
			PresentSeason: true, PresentEpisode: true},
	)
	if err != nil || preview.Server.Version != "10.11.11" {
		t.Fatalf("unexpected 10.11.11 preview version or error: %v", err)
	}
	if !slices.Contains(preview.Effects, "dispatch is disabled for this server version") {
		t.Fatal("preview does not disclose that dispatch is disabled")
	}
}
