package approval

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	EpisodeMetadataRefreshAction = "jellyfin_episode_metadata_refresh"
	SonarrSeriesAddAction        = "sonarr_series_add"
	SupportedJellyfinVersion     = "10.10.7"
	PreviewJellyfinVersion       = "10.11.11"
)

var (
	ErrUnsupportedVersion    = errors.New("unsupported Jellyfin version")
	ErrInvalidServerIdentity = errors.New("invalid Jellyfin server identity")
	ErrInvalidEpisode        = errors.New("invalid episode identity")

	guidPattern = regexp.MustCompile(`^(?:[0-9A-Fa-f]{32}|[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12})$`)
)

// CanonicalJellyfinID gives equivalent GUID spellings one stable identity.
func CanonicalJellyfinID(id string) (string, error) {
	if !guidPattern.MatchString(id) {
		return "", fmt.Errorf("invalid Jellyfin identity")
	}
	return strings.ToLower(strings.ReplaceAll(id, "-", "")), nil
}

// EpisodeTargetReferences extracts canonical server and item identities.
func EpisodeTargetReferences(targetRef string) (serverRef, itemID string, err error) {
	parts := strings.Split(targetRef, ":")
	if len(parts) != 4 || parts[0] != "jellyfin" || parts[2] != "episode" {
		return "", "", fmt.Errorf("invalid episode target reference")
	}
	serverID, err := CanonicalJellyfinID(parts[1])
	if err != nil {
		return "", "", fmt.Errorf("invalid episode target reference")
	}
	itemID, err = CanonicalJellyfinID(parts[3])
	if err != nil {
		return "", "", fmt.Errorf("invalid episode target reference")
	}
	return "jellyfin:" + serverID, itemID, nil
}

type ServerIdentity struct {
	ID      string
	Name    string
	Version string
}

type EpisodeIdentity struct {
	ID             string
	Name           string
	Type           string
	SeriesID       string
	SeasonNumber   int
	EpisodeNumber  int
	PresentSeason  bool
	PresentEpisode bool
}

type RefreshQuery struct {
	MetadataRefreshMode string `json:"metadataRefreshMode"`
	ImageRefreshMode    string `json:"imageRefreshMode"`
	ReplaceAllMetadata  bool   `json:"replaceAllMetadata"`
	ReplaceAllImages    bool   `json:"replaceAllImages"`
	RegenerateTrickplay bool   `json:"regenerateTrickplay"`
}

type EpisodeRefreshPreview struct {
	Action  string          `json:"action"`
	Server  ServerIdentity  `json:"server"`
	Target  EpisodeIdentity `json:"target"`
	Query   RefreshQuery    `json:"query"`
	Result  string          `json:"result"`
	Effects []string        `json:"effects"`
	Undo    bool            `json:"automaticUndo"`
}

// BuildEpisodeRefreshPreview creates a fixed preview for a candidate episode.
// It performs no network request and does not authorize or execute a write.
func BuildEpisodeRefreshPreview(server ServerIdentity, episode EpisodeIdentity) (EpisodeRefreshPreview, string, error) {
	if server.Version != SupportedJellyfinVersion && server.Version != PreviewJellyfinVersion {
		return EpisodeRefreshPreview{}, "", ErrUnsupportedVersion
	}
	if strings.TrimSpace(server.ID) == "" || strings.TrimSpace(server.Name) == "" ||
		server.Name != strings.TrimSpace(server.Name) || len(server.Name) > 256 ||
		!guidPattern.MatchString(server.ID) {
		return EpisodeRefreshPreview{}, "", ErrInvalidServerIdentity
	}
	if episode.Type != "Episode" || !guidPattern.MatchString(episode.ID) ||
		strings.TrimSpace(episode.SeriesID) == "" ||
		!guidPattern.MatchString(episode.SeriesID) || !episode.PresentSeason ||
		!episode.PresentEpisode || episode.SeasonNumber < 0 || episode.EpisodeNumber < 0 ||
		len(strings.TrimSpace(episode.Name)) > 256 {
		return EpisodeRefreshPreview{}, "", ErrInvalidEpisode
	}
	preview := EpisodeRefreshPreview{
		Action: EpisodeMetadataRefreshAction,
		Server: ServerIdentity{
			ID:      strings.TrimSpace(server.ID),
			Name:    strings.TrimSpace(server.Name),
			Version: server.Version,
		},
		Target: EpisodeIdentity{
			ID:             episode.ID,
			Name:           strings.TrimSpace(episode.Name),
			Type:           "Episode",
			SeriesID:       episode.SeriesID,
			SeasonNumber:   episode.SeasonNumber,
			EpisodeNumber:  episode.EpisodeNumber,
			PresentSeason:  true,
			PresentEpisode: true,
		},
		Query: RefreshQuery{
			MetadataRefreshMode: "Default",
			ImageRefreshMode:    "None",
			ReplaceAllMetadata:  false,
			ReplaceAllImages:    false,
			RegenerateTrickplay: false,
		},
		Result: "accepted/unconfirmed",
		Effects: []string{
			"metadata and provider activity may change",
			"artwork or plugin side effects remain possible",
			"child-item scope is not independently verified",
			"completion is not established by an accepted response",
		},
		Undo: false,
	}
	if server.Version == PreviewJellyfinVersion {
		preview.Effects = append(preview.Effects, "dispatch is disabled for this server version")
	}
	_, err := json.Marshal(preview)
	if err != nil {
		return EpisodeRefreshPreview{}, "", fmt.Errorf("could not encode episode preview: %w", err)
	}
	targetRef := fmt.Sprintf("jellyfin:%s:episode:%s", preview.Server.ID, preview.Target.ID)
	if len(targetRef) > 256 {
		return EpisodeRefreshPreview{}, "", ErrInvalidEpisode
	}
	return preview, targetRef, nil
}
