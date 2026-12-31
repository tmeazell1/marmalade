package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/tmeazell1/marmalade/internal/addgate"
	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/obs"
)

type householdSeriesRequestKey struct{}

type householdSeriesCapability struct {
	mu      sync.Mutex
	used    bool
	request HouseholdSeriesRequest
}

// HouseholdSeriesRequest resolves a unique title and year and prepares a confirmation
// without performing an addition. It must not trust the model's selection.
type HouseholdSeriesRequest func(context.Context, string, int) error

// WithHouseholdSeriesRequest grants a single authenticated turn the ability to prepare a confirmation.
func WithHouseholdSeriesRequest(ctx context.Context, request HouseholdSeriesRequest) context.Context {
	return context.WithValue(ctx, householdSeriesRequestKey{}, &householdSeriesCapability{request: request})
}

func householdSeriesRequest(ctx context.Context) *householdSeriesCapability {
	request, _ := ctx.Value(householdSeriesRequestKey{}).(*householdSeriesCapability)
	if request == nil || request.request == nil {
		return nil
	}
	return request
}

// NewHouseholdMedia creates a separate family-only registry; it does not grant write access.
// A nil library leaves streaming-library availability unknown.
func NewHouseholdMedia(client *sonarr.Client, quota addgate.QuotaReader, minFreePercent float64, redact func(string) string, library *jellyfin.Client) (*Registry, error) {
	if client == nil || redact == nil || math.IsNaN(minFreePercent) || minFreePercent < 0 || minFreePercent >= 100 {
		return nil, fmt.Errorf("invalid household media configuration")
	}
	if minFreePercent == 0 {
		minFreePercent = addgate.DefaultMinFreePercent
	}
	r := &Registry{
		sonarr: client, jellyfin: library, quota: quota, minFreePercent: minFreePercent, redact: redact,
		entries: map[string]registered{}, ceiling: TierRead, familyOnly: true, householdMedia: true,
	}
	if err := r.add(TierRead, map[string]entry{
		"lookup_series_candidates": {
			Definition{"lookup_series_candidates", "Find possible series by title. Results are candidates, not additions or proof of availability.", json.RawMessage(lookupSeriesSchema)},
			r.householdLookupSeries,
		},
		"get_storage_space": {
			Definition{"get_storage_space", "Get available household account storage.", json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
			r.householdStorageSpace,
		},
		"search_titles": {
			Definition{"search_titles", "Find series or movies by title in the streaming library, and series tracked for the household. Listings are not proof of playability.", json.RawMessage(searchTitlesSchema)},
			r.householdSearchTitles,
		},
		"get_season_episodes": {
			Definition{"get_season_episodes", "List a tracked series' episodes for a season by exact title and year. Files reported by the library are not proof of playability.", json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","minLength":1,"maxLength":128},"year":{"type":"integer","minimum":0,"maximum":9999},"season":{"type":"integer","minimum":0,"maximum":10000},"page":{"type":"integer","minimum":1,"maximum":1000000}},"required":["title","year","season","page"],"additionalProperties":false}`)},
			r.householdSeasonEpisodes,
		},
		"get_download_queue": {
			Definition{"get_download_queue", "List one page of series currently in the household download queue. It does not include movies or prove that a title will be playable.", json.RawMessage(missingSchema)},
			r.householdDownloadQueue,
		},
	}); err != nil {
		return nil, fmt.Errorf("household tool registration: %w", err)
	}
	if err := r.add(TierApprove, map[string]entry{
		"add_series": {
			Definition{"add_series", "Prepare a confirmation for the matching title and year. This does not add the series.", json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","minLength":1,"maxLength":128},"year":{"type":"integer","minimum":0,"maximum":9999}},"required":["title","year"],"additionalProperties":false}`)},
			r.prepareHouseholdSeries,
		},
	}); err != nil {
		return nil, fmt.Errorf("household tool registration: %w", err)
	}
	return r, nil
}

func (r *Registry) householdDownloadQueue(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		Page int `json:"page"`
	}](raw)
	if err != nil || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid queue request")
	}
	queue, err := r.sonarr.Queue(ctx, args.Page, pageSize)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("the series queue is unavailable")
	}
	start := (args.Page - 1) * pageSize
	if queue.Page != args.Page || queue.TotalRecords < 0 || len(queue.Records) > pageSize ||
		(len(queue.Records) > 0 && start+len(queue.Records) > queue.TotalRecords) ||
		(len(queue.Records) == 0 && start < queue.TotalRecords) {
		return nil, fmt.Errorf("the series queue is unavailable")
	}
	series, err := r.sonarr.Series(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("the series queue is unavailable")
	}
	titles := make(map[int]string, len(series))
	ambiguous := make(map[int]bool)
	for _, entry := range series {
		title := r.text(strings.TrimSpace(entry.Title))
		if entry.ID > 0 && householdMediaTitle(title) {
			if _, exists := titles[entry.ID]; exists {
				ambiguous[entry.ID] = true
			}
			titles[entry.ID] = title
		}
	}
	type item struct {
		Title  string `json:"title"`
		Status string `json:"status"`
	}
	items := make([]item, 0, len(queue.Records))
	partial := false
	for _, entry := range queue.Records {
		title, ok := titles[entry.SeriesID]
		if !ok || ambiguous[entry.SeriesID] {
			partial = true
			continue
		}
		status := "unknown"
		switch strings.ToLower(entry.Status) {
		case "queued":
			status = "queued"
		case "downloading":
			status = "downloading"
		case "paused":
			status = "paused"
		case "completed":
			status = "processing"
		}
		items = append(items, item{title, status})
	}
	hasMore := start+len(queue.Records) < queue.TotalRecords
	return observedPage("library", struct {
		Page    int    `json:"page"`
		HasMore bool   `json:"has_more"`
		Items   []item `json:"items"`
		Notice  string `json:"notice"`
	}{args.Page, hasMore, items, "Series only; queue entries do not guarantee availability."}, args.Page, hasMore, partial), nil
}

func (r *Registry) householdSearchTitles(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		MediaType string `json:"media_type"`
		Title     string `json:"title"`
		Page      int    `json:"page"`
	}](raw)
	if err != nil || (args.MediaType != "series" && args.MediaType != "movie") || !householdMediaTitle(args.Title) || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid title search")
	}
	type item struct {
		Title string `json:"title"`
		Year  int    `json:"year"`
	}
	type source struct {
		Status  string `json:"status"`
		HasMore bool   `json:"has_more"`
		Items   []item `json:"items"`
	}
	convert := func(found searchResult, err error) (source, bool) {
		out := source{Status: "unavailable", Items: []item{}}
		if err != nil {
			return out, true
		}
		out.Status = "ok"
		out.HasMore = found.HasMore != nil && *found.HasMore
		partial := found.Outcome != obs.Complete
		for _, match := range found.Items {
			if !householdMediaTitle(match.Title) || match.Year < 0 || match.Year > 9999 {
				partial = true
				continue
			}
			out.Items = append(out.Items, item{match.Title, match.Year})
		}
		return out, partial
	}
	streaming := source{Status: "unavailable", Items: []item{}}
	tracked := source{Status: "not_applicable", Items: []item{}}
	partial := false
	if args.MediaType == "series" {
		found, err := r.searchArrTitles(ctx, "series", normalizeTitle(args.Title), args.Page)
		var incomplete bool
		tracked, incomplete = convert(found, err)
		partial = partial || incomplete
	}
	if r.jellyfin != nil {
		found, err := r.searchJellyfinTitles(ctx, args.MediaType, args.Title, args.Page)
		var incomplete bool
		streaming, incomplete = convert(found, err)
		partial = partial || incomplete
	} else {
		partial = true
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if streaming.Status == "unavailable" && tracked.Status != "ok" {
		return nil, fmt.Errorf("the library search is unavailable")
	}
	return observedPage("library", struct {
		MediaType string `json:"media_type"`
		Page      int    `json:"page"`
		Tracked   source `json:"tracked_series"`
		Streaming source `json:"streaming_library"`
		Notice    string `json:"notice"`
	}{args.MediaType, args.Page, tracked, streaming,
		"Listings do not guarantee that a title is playable."}, args.Page, tracked.HasMore || streaming.HasMore, partial), nil
}

func (r *Registry) householdSeasonEpisodes(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		Title  string `json:"title"`
		Year   *int   `json:"year"`
		Season *int   `json:"season"`
		Page   int    `json:"page"`
	}](raw)
	if err != nil || !householdMediaTitle(args.Title) || args.Year == nil || *args.Year < 0 || *args.Year > 9999 ||
		args.Season == nil || *args.Season < 0 || *args.Season > 10000 || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid season request")
	}
	series, err := r.sonarr.Series(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("the library is unavailable")
	}
	seriesID, matches := 0, 0
	for _, item := range series {
		if normalizeTitle(item.Title) == normalizeTitle(args.Title) && item.Year == *args.Year {
			matches++
			seriesID = item.ID
		}
	}
	if matches != 1 || seriesID <= 0 {
		return nil, fmt.Errorf("could not identify one matching series; check the title and year")
	}
	episodes, err := r.sonarr.Episodes(ctx, seriesID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("the episodes are unavailable")
	}
	type episode struct {
		Number  int    `json:"episode"`
		Title   string `json:"title"`
		HasFile bool   `json:"has_file"`
	}
	items := make([]episode, 0)
	partial := false
	for _, item := range episodes {
		if item.SeasonNumber != *args.Season {
			continue
		}
		title := r.text(strings.TrimSpace(item.Title))
		if item.SeriesID != seriesID || item.EpisodeNumber < 0 || item.EpisodeNumber > 10000 || !householdMediaTitle(title) {
			partial = true
			continue
		}
		items = append(items, episode{item.EpisodeNumber, title, item.HasFile})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Number < items[j].Number })
	start := min((args.Page-1)*pageSize, len(items))
	end := min(start+pageSize, len(items))
	hasMore := end < len(items)
	return observedPage("library", struct {
		Season  int       `json:"season"`
		Page    int       `json:"page"`
		HasMore bool      `json:"has_more"`
		Items   []episode `json:"items"`
		Notice  string    `json:"notice"`
	}{*args.Season, args.Page, hasMore, items[start:end],
		"A file reported here is not proof that the episode is playable."}, args.Page, hasMore, partial), nil
}

func householdMediaTitle(title string) bool {
	return title != "" && strings.TrimSpace(title) == title && utf8.ValidString(title) &&
		utf8.RuneCountInString(title) <= 128 && normalizeTitle(title) != "" &&
		!strings.ContainsAny(title, `/\`) && strings.IndexFunc(title, unicode.IsControl) < 0
}

func (r *Registry) householdLookupSeries(ctx context.Context, raw json.RawMessage) (any, error) {
	value, err := r.lookupSeriesCandidates(ctx, raw)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("the series search could not be completed")
	}
	response, ok := value.(result)
	if !ok {
		return nil, fmt.Errorf("the series search could not be completed")
	}
	data, ok := response.Data.(seriesCandidatesResult)
	if !ok {
		return nil, fmt.Errorf("the series search could not be completed")
	}
	type candidate struct {
		Title     string `json:"title"`
		Year      int    `json:"year"`
		InLibrary string `json:"in_library"`
	}
	items := make([]candidate, 0, len(data.Items))
	for _, item := range data.Items {
		if !householdMediaTitle(item.Title) {
			response.Status = obs.Partial
			continue
		}
		existing := "unknown"
		if item.InSonarr == "present" {
			existing = "yes"
		} else if item.InSonarr == "not_listed_by_tvdb_id" {
			existing = "not_found"
		}
		items = append(items, candidate{item.Title, item.Year, existing})
	}
	response.Data = struct {
		Page    int         `json:"page"`
		HasMore bool        `json:"has_more"`
		Items   []candidate `json:"items"`
		Notice  string      `json:"notice"`
	}{data.Page, data.HasMore, items, "These are possible matches. Nothing has been added."}
	return response, nil
}

func (r *Registry) prepareHouseholdSeries(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		Title string `json:"title"`
		Year  *int   `json:"year"`
	}](raw)
	if err != nil || !householdMediaTitle(args.Title) || args.Year == nil || *args.Year < 0 || *args.Year > 9999 {
		return nil, fmt.Errorf("invalid series selection")
	}
	request := householdSeriesRequest(ctx)
	if request == nil || familyUser(ctx) == "" {
		return nil, fmt.Errorf("tool access denied")
	}
	request.mu.Lock()
	defer request.mu.Unlock()
	if request.used {
		return nil, fmt.Errorf("a confirmation has already been prepared")
	}
	if err := request.request(ctx, args.Title, *args.Year); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("the series confirmation could not be prepared")
	}
	request.used = true
	return observedStatus("sonarr", map[string]string{"message": "A confirmation is ready. Nothing has been added."}, obs.Complete), nil
}
