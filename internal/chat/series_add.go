package chat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type seriesAddChoice struct {
	ID    int    `json:"id"`
	Label string `json:"label"`
}

type seriesAddOptions struct {
	Profiles     []seriesAddChoice `json:"profiles"`
	Destinations []seriesAddChoice `json:"destinations"`
}

func (w *Web) seriesAddOptions(ctx context.Context) (seriesAddOptions, error) {
	profiles, err := w.sonarr.QualityProfiles(ctx)
	if err != nil {
		return seriesAddOptions{}, err
	}
	roots, err := w.sonarr.RootFolders(ctx)
	if err != nil {
		return seriesAddOptions{}, err
	}
	if len(profiles) > 100 || len(roots) > 100 {
		return seriesAddOptions{}, fmt.Errorf("too many series options")
	}
	options := seriesAddOptions{Profiles: []seriesAddChoice{}, Destinations: []seriesAddChoice{}}
	seenProfiles, seenRoots := map[int]bool{}, map[int]bool{}
	for _, profile := range profiles {
		name := strings.TrimSpace(profile.Name)
		if profile.ID <= 0 || seenProfiles[profile.ID] || name == "" || !utf8.ValidString(name) ||
			utf8.RuneCountInString(name) > 256 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return seriesAddOptions{}, fmt.Errorf("invalid quality profile")
		}
		seenProfiles[profile.ID] = true
		options.Profiles = append(options.Profiles, seriesAddChoice{profile.ID, w.redact(name)})
	}
	for _, root := range roots {
		if root.ID <= 0 || seenRoots[root.ID] || strings.TrimSpace(root.Path) == "" ||
			strings.ContainsAny(root.Path, "\x00\r\n") || root.Accessible == nil {
			return seriesAddOptions{}, fmt.Errorf("invalid destination")
		}
		seenRoots[root.ID] = true
		if *root.Accessible {
			options.Destinations = append(options.Destinations, seriesAddChoice{
				root.ID, fmt.Sprintf("Destination #%d (path hidden)", root.ID),
			})
		}
	}
	if len(options.Profiles) == 0 || len(options.Destinations) == 0 {
		return seriesAddOptions{}, fmt.Errorf("series options are unavailable")
	}
	return options, nil
}

func findSeriesAddChoice(choices []seriesAddChoice, id int) (seriesAddChoice, bool) {
	for _, choice := range choices {
		if choice.ID == id {
			return choice, true
		}
	}
	return seriesAddChoice{}, false
}

type seriesAddInput struct {
	TVDBID        int    `json:"tvdb_id"`
	ProfileID     int    `json:"profile_id"`
	DestinationID int    `json:"destination_id"`
	Monitor       string `json:"monitor"`
	SearchMissing *bool  `json:"search_missing"`
}

type seriesAddPreview struct {
	PreviewOnly   bool            `json:"preview_only"`
	TVDBID        int             `json:"tvdb_id"`
	Title         string          `json:"title"`
	Year          int             `json:"year"`
	SeriesType    string          `json:"series_type"`
	KnownSeasons  []int           `json:"known_seasons"`
	Profile       seriesAddChoice `json:"profile"`
	Destination   seriesAddChoice `json:"destination"`
	Monitor       string          `json:"monitor"`
	SearchMissing bool            `json:"search_missing"`
	Notice        string          `json:"notice"`
}

var errSeriesAlreadyManaged = errors.New("series is already listed in Sonarr")

func (w *Web) buildSeriesAddPreview(ctx context.Context, input seriesAddInput) (seriesAddPreview, error) {
	options, err := w.seriesAddOptions(ctx)
	if err != nil {
		return seriesAddPreview{}, err
	}
	profile, ok := findSeriesAddChoice(options.Profiles, input.ProfileID)
	if !ok {
		return seriesAddPreview{}, fmt.Errorf("selected profile is unavailable")
	}
	destination, ok := findSeriesAddChoice(options.Destinations, input.DestinationID)
	if !ok {
		return seriesAddPreview{}, fmt.Errorf("selected destination is unavailable")
	}
	managed, err := w.sonarr.Series(ctx)
	if err != nil {
		return seriesAddPreview{}, err
	}
	for _, item := range managed {
		if item.ID <= 0 || item.TVDBID <= 0 || strings.TrimSpace(item.Title) == "" {
			return seriesAddPreview{}, fmt.Errorf("incomplete Sonarr series list")
		}
		if item.TVDBID == input.TVDBID {
			return seriesAddPreview{}, errSeriesAlreadyManaged
		}
	}
	matches, err := w.sonarr.LookupSeriesByTVDBID(ctx, input.TVDBID)
	if err != nil {
		return seriesAddPreview{}, err
	}
	if len(matches) != 1 {
		return seriesAddPreview{}, fmt.Errorf("series lookup is ambiguous")
	}
	item := matches[0]
	name := strings.TrimSpace(item.Title)
	if item.TVDBID != input.TVDBID || name == "" || !utf8.ValidString(name) ||
		utf8.RuneCountInString(name) > 256 || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		item.Year < 0 || item.Year > 9999 || item.Seasons == nil || len(item.Seasons) > 200 ||
		(item.SeriesType != "standard" && item.SeriesType != "daily" && item.SeriesType != "anime") {
		return seriesAddPreview{}, fmt.Errorf("invalid series candidate")
	}
	seasons := make([]int, 0, len(item.Seasons))
	seen := map[int]bool{}
	for _, season := range item.Seasons {
		if season.Number == nil || *season.Number < 0 || *season.Number > 10000 || seen[*season.Number] {
			return seriesAddPreview{}, fmt.Errorf("invalid series seasons")
		}
		seen[*season.Number] = true
		seasons = append(seasons, *season.Number)
	}
	sort.Ints(seasons)
	return seriesAddPreview{
		PreviewOnly: true, TVDBID: item.TVDBID, Title: w.redact(name), Year: item.Year,
		SeriesType: item.SeriesType, KnownSeasons: seasons, Profile: profile, Destination: destination,
		Monitor: input.Monitor, SearchMissing: *input.SearchMissing,
		Notice: "Planning preview only: nothing was added or approved. A search may start downloads; monitoring and future seasons require further review. A missing TVDB match does not prove there is no duplicate. This preview can become stale and cannot authorize an add.",
	}, nil
}

func (w *Web) handleSeriesAddPreview(out http.ResponseWriter, req *http.Request) {
	if w.sonarr == nil || w.redact == nil {
		writeJSON(out, http.StatusServiceUnavailable, map[string]string{"error": "series preview unavailable"})
		return
	}
	var data any
	var err error
	if req.URL.Path == "/api/series-add/options" {
		var input struct{}
		if !decodeBody(out, req, &input) {
			return
		}
		data, err = w.seriesAddOptions(req.Context())
	} else {
		var input seriesAddInput
		if !decodeBody(out, req, &input) {
			return
		}
		if input.TVDBID <= 0 || input.TVDBID > 2147483647 || input.ProfileID <= 0 || input.DestinationID <= 0 ||
			(input.Monitor != "all" && input.Monitor != "none") || input.SearchMissing == nil ||
			(input.Monitor == "none" && *input.SearchMissing) {
			writeJSON(out, http.StatusBadRequest, map[string]string{"error": "invalid series preview settings"})
			return
		}
		data, err = w.buildSeriesAddPreview(req.Context(), input)
	}
	status := http.StatusOK
	if err != nil {
		if errors.Is(err, errSeriesAlreadyManaged) {
			status = http.StatusConflict
			data = map[string]string{"error": "series is already listed in Sonarr"}
		} else {
			status = http.StatusBadGateway
			data = map[string]string{"error": "could not build series preview; check Sonarr and the selected settings"}
		}
	}
	err = w.auth.withValid(req, func(check func() (time.Time, bool)) error {
		if _, valid := check(); !valid {
			return errSessionInvalid
		}
		writeJSON(out, status, data)
		return nil
	})
	if errors.Is(err, errSessionInvalid) {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
	}
}
