package sonarr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tmeazell1/marmalade/internal/clients/api"
)

// SeriesAddRequest is a server-side draft; RootFolderPath must not be exposed.
type SeriesAddRequest struct {
	Title            string                  `json:"title"`
	TVDBID           int                     `json:"tvdbId"`
	QualityProfileID int                     `json:"qualityProfileId"`
	RootFolderPath   string                  `json:"rootFolderPath"`
	SeriesType       string                  `json:"seriesType"`
	SeasonFolder     bool                    `json:"seasonFolder"`
	Monitored        bool                    `json:"monitored"`
	MonitorNewItems  string                  `json:"monitorNewItems"`
	Tags             []int                   `json:"tags"`
	AddOptions       SeriesAddRequestOptions `json:"addOptions"`
}

type SeriesAddRequestOptions struct {
	Monitor                      string `json:"monitor"`
	SearchForMissingEpisodes     bool   `json:"searchForMissingEpisodes"`
	SearchForCutoffUnmetEpisodes bool   `json:"searchForCutoffUnmetEpisodes"`
}

var (
	errInvalidSeriesAddRequest = errors.New("invalid or unsupported series-add request")
	errSeriesAddOutcomeUnknown = errors.New("series-add outcome unknown; do not retry automatically")
)

func (request SeriesAddRequest) ValidForInitialAdd() bool {
	return request.Title != "" && request.Title == strings.TrimSpace(request.Title) &&
		utf8.ValidString(request.Title) && utf8.RuneCountInString(request.Title) <= 256 &&
		strings.IndexFunc(request.Title, unicode.IsControl) < 0 &&
		request.TVDBID > 0 && request.TVDBID <= 2147483647 &&
		request.QualityProfileID > 0 && request.QualityProfileID <= 2147483647 &&
		request.RootFolderPath != "" && strings.TrimSpace(request.RootFolderPath) != "" &&
		len(request.RootFolderPath) <= 4096 && utf8.ValidString(request.RootFolderPath) &&
		strings.IndexFunc(request.RootFolderPath, unicode.IsControl) < 0 &&
		(request.SeriesType == "standard" || request.SeriesType == "daily" || request.SeriesType == "anime") &&
		(request.MonitorNewItems == "all" || request.MonitorNewItems == "none") &&
		(request.AddOptions.Monitor == "all" || request.AddOptions.Monitor == "none") &&
		request.Monitored == (request.AddOptions.Monitor == "all") &&
		// At most the single requester tag.
		request.Tags != nil && (len(request.Tags) == 0 || (len(request.Tags) == 1 && request.Tags[0] > 0)) &&
		(!request.AddOptions.SearchForMissingEpisodes || request.AddOptions.Monitor == "all") &&
		!request.AddOptions.SearchForCutoffUnmetEpisodes
}

// AddSeries requires the caller to claim a durable authorized attempt first.
// Success indicates acceptance, not completion of refresh or download.
func (c *Client) AddSeries(ctx context.Context, request SeriesAddRequest) (int, error) {
	if !request.ValidForInitialAdd() {
		return 0, errInvalidSeriesAddRequest
	}
	body, err := json.Marshal(request)
	if err != nil {
		return 0, errInvalidSeriesAddRequest
	}
	status, response, err := c.api.PostJSONStatus(ctx, "/api/v3/series", bytes.NewReader(body))
	if err != nil || status != http.StatusCreated {
		return 0, errSeriesAddOutcomeUnknown
	}
	var created struct {
		ID               *int    `json:"id"`
		Title            *string `json:"title"`
		TVDBID           *int    `json:"tvdbId"`
		QualityProfileID *int    `json:"qualityProfileId"`
		RootFolderPath   *string `json:"rootFolderPath"`
		SeriesType       *string `json:"seriesType"`
		SeasonFolder     *bool   `json:"seasonFolder"`
		Monitored        *bool   `json:"monitored"`
		MonitorNewItems  *string `json:"monitorNewItems"`
		Tags             []int   `json:"tags"`
	}
	if !uniqueSeriesAddResponseFields(response) || api.DecodeJSON(response, &created) != nil ||
		created.ID == nil || *created.ID <= 0 ||
		created.Title == nil || *created.Title != request.Title ||
		created.TVDBID == nil || *created.TVDBID != request.TVDBID ||
		created.QualityProfileID == nil || *created.QualityProfileID != request.QualityProfileID ||
		created.RootFolderPath == nil || *created.RootFolderPath != request.RootFolderPath ||
		created.SeriesType == nil || *created.SeriesType != request.SeriesType ||
		created.SeasonFolder == nil || *created.SeasonFolder != request.SeasonFolder ||
		created.Monitored == nil || *created.Monitored != request.Monitored ||
		created.MonitorNewItems == nil || *created.MonitorNewItems != request.MonitorNewItems ||
		(len(request.Tags) != 0 && !slices.Equal(created.Tags, request.Tags)) {
		return 0, errSeriesAddOutcomeUnknown
	}
	return *created.ID, nil
}

func uniqueSeriesAddResponseFields(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		name, ok := token.(string)
		if !ok || len(name) > 256 || len(seen) >= 256 || seen[strings.ToLower(name)] {
			return false
		}
		seen[strings.ToLower(name)] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return false
		}
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') {
		return false
	}
	var extra json.RawMessage
	return decoder.Decode(&extra) == io.EOF
}
