package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/tmeazell1/marmalade/internal/obs"
)

type titleMatch struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Year       int    `json:"year,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
	HasFile    *bool  `json:"has_file,omitempty"`
	Match      string `json:"match"`
	rank       int
}

type searchResult struct {
	Source  string       `json:"source"`
	Status  string       `json:"status"`
	Outcome obs.Status   `json:"outcome"`
	Error   string       `json:"error,omitempty"`
	Total   *int         `json:"total,omitempty"`
	HasMore *bool        `json:"has_more,omitempty"`
	Items   []titleMatch `json:"items,omitempty"`
}

type seriesCandidate struct {
	TVDBID   int    `json:"tvdb_id"`
	Title    string `json:"title"`
	Year     int    `json:"year,omitempty"`
	InSonarr string `json:"in_sonarr"`
}

type seriesCandidatesResult struct {
	Page           int               `json:"page"`
	Total          int               `json:"total"`
	HasMore        bool              `json:"has_more"`
	DuplicateCheck string            `json:"duplicate_check"`
	Items          []seriesCandidate `json:"items"`
	Notice         string            `json:"notice"`
}

func (r *Registry) lookupSeriesCandidates(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		Title string `json:"title"`
		Page  int    `json:"page"`
	}](raw)
	if err != nil || normalizeTitle(args.Title) == "" || len([]rune(args.Title)) > 128 || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	found, err := r.sonarr.LookupSeries(ctx, args.Title)
	if err != nil {
		return nil, err
	}
	for _, item := range found {
		if item.TVDBID <= 0 || strings.TrimSpace(item.Title) == "" || item.Year < 0 || item.Year > 9999 {
			return nil, fmt.Errorf("invalid Sonarr catalog response")
		}
	}
	managed, managedErr := r.sonarr.Series(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	known := make(map[int]bool, len(managed))
	check := "complete"
	if managedErr != nil {
		check = "unavailable"
	} else {
		for _, item := range managed {
			if item.ID <= 0 || item.TVDBID <= 0 || strings.TrimSpace(item.Title) == "" {
				check = "incomplete"
			} else {
				known[item.TVDBID] = true
			}
		}
	}
	start := (args.Page - 1) * pageSize
	if start > len(found) {
		start = len(found)
	}
	end := min(start+pageSize, len(found))
	items := make([]seriesCandidate, 0, end-start)
	for _, item := range found[start:end] {
		existing := "unknown"
		if known[item.TVDBID] {
			existing = "present"
		} else if check == "complete" {
			existing = "not_listed_by_tvdb_id"
		}
		items = append(items, seriesCandidate{TVDBID: item.TVDBID, Title: r.text(strings.TrimSpace(item.Title)), Year: item.Year, InSonarr: existing})
	}
	hasMore := end < len(found)
	status := obs.Complete
	if args.Page != 1 || hasMore || check != "complete" {
		status = obs.Partial
	}
	return observedStatus("sonarr", seriesCandidatesResult{args.Page, len(found), hasMore, check, items,
		"Catalog candidates only; no series was added. A missing TVDB match does not prove there is no duplicate."}, status), nil
}

func normalizeTitle(s string) string {
	var b strings.Builder
	space := false
	for _, c := range s {
		if unicode.IsLetter(c) || unicode.IsNumber(c) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(unicode.ToLower(c))
			space = false
		} else {
			space = true
		}
	}
	return b.String()
}

func titleRank(query, title string, alternates []string) (int, string, bool) {
	main := normalizeTitle(title)
	if main == query {
		return 0, "exact", true
	}
	for _, alternate := range alternates {
		if normalizeTitle(alternate) == query {
			return 1, "alternate_exact", true
		}
	}
	if strings.Contains(main, query) {
		return 2, "partial", true
	}
	for _, alternate := range alternates {
		if strings.Contains(normalizeTitle(alternate), query) {
			return 3, "alternate_partial", true
		}
	}
	return 0, "", false
}

func pageMatches(source string, matches []titleMatch, page int) searchResult {
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].rank != matches[j].rank {
			return matches[i].rank < matches[j].rank
		}
		if matches[i].Title != matches[j].Title {
			return matches[i].Title < matches[j].Title
		}
		return matches[i].ID < matches[j].ID
	})
	start := (page - 1) * pageSize
	total := len(matches)
	if start > total {
		start = total
	}
	end := min(start+pageSize, total)
	hasMore := end < total
	outcome := obs.Complete
	if page != 1 || hasMore {
		outcome = obs.Partial
	}
	return searchResult{Source: source, Status: "ok", Outcome: outcome, Total: &total, HasMore: &hasMore, Items: matches[start:end]}
}

func (r *Registry) searchTitles(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		MediaType string `json:"media_type"`
		Title     string `json:"title"`
		Page      int    `json:"page"`
	}](raw)
	query := normalizeTitle(args.Title)
	if err != nil || (args.MediaType != "series" && args.MediaType != "movie") ||
		query == "" || len([]rune(args.Title)) > 128 || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	source := "sonarr"
	if args.MediaType == "movie" {
		source = "radarr"
	}
	arrResult, arrErr := r.searchArrTitles(ctx, args.MediaType, query, args.Page)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if arrErr != nil {
		arrResult = searchResult{Source: source, Status: "error", Outcome: obs.Classify(arrErr), Error: r.text(arrErr.Error())}
	}
	jellyResult, jellyErr := r.searchJellyfinTitles(ctx, args.MediaType, strings.TrimSpace(args.Title), args.Page)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if jellyErr != nil {
		jellyResult = searchResult{Source: "jellyfin", Status: "error", Outcome: obs.Classify(jellyErr), Error: r.text(jellyErr.Error())}
	}
	status := obs.Worst(arrResult.Outcome, jellyResult.Outcome)
	if (arrErr != nil) != (jellyErr != nil) {
		status = obs.Partial
	}
	return observedStatus(source+"+jellyfin", struct {
		MediaType string         `json:"media_type"`
		Query     string         `json:"query"`
		Page      int            `json:"page"`
		Sources   []searchResult `json:"sources"`
	}{args.MediaType, r.text(args.Title), args.Page, []searchResult{arrResult, jellyResult}}, status), nil
}

func (r *Registry) searchArrTitles(ctx context.Context, mediaType, query string, page int) (searchResult, error) {
	matches := make([]titleMatch, 0)
	if mediaType == "series" {
		series, err := r.sonarr.Series(ctx)
		if err != nil {
			return searchResult{}, err
		}
		for _, item := range series {
			alternates := make([]string, 0, len(item.AlternateTitles))
			for _, alt := range item.AlternateTitles {
				alternates = append(alternates, alt.Title)
			}
			rank, match, ok := titleRank(query, item.Title, alternates)
			if !ok {
				continue
			}
			if item.ID < 1 || item.Title == "" {
				return searchResult{}, fmt.Errorf("invalid Sonarr series search result")
			}
			externalID := ""
			if item.TVDBID > 0 {
				externalID = strconv.Itoa(item.TVDBID)
			}
			matches = append(matches, titleMatch{ID: strconv.Itoa(item.ID), Title: r.text(item.Title), Year: item.Year, ExternalID: externalID, Match: match, rank: rank})
		}
		return pageMatches("sonarr", matches, page), nil
	}
	movies, err := r.radarr.Movies(ctx)
	if err != nil {
		return searchResult{}, err
	}
	for _, item := range movies {
		alternates := make([]string, 0, len(item.AlternateTitles))
		for _, alt := range item.AlternateTitles {
			alternates = append(alternates, alt.Title)
		}
		rank, match, ok := titleRank(query, item.Title, alternates)
		if !ok {
			continue
		}
		if item.ID < 1 || item.Title == "" {
			return searchResult{}, fmt.Errorf("invalid Radarr movie search result")
		}
		externalID := ""
		if item.TMDBID > 0 {
			externalID = strconv.Itoa(item.TMDBID)
		}
		hasFile := item.HasFile
		matches = append(matches, titleMatch{ID: strconv.Itoa(item.ID), Title: r.text(item.Title), Year: item.Year, ExternalID: externalID, HasFile: &hasFile, Match: match, rank: rank})
	}
	return pageMatches("radarr", matches, page), nil
}

func (r *Registry) searchJellyfinTitles(ctx context.Context, mediaType, title string, page int) (searchResult, error) {
	itemType, provider := "Series", "tvdb"
	if mediaType == "movie" {
		itemType, provider = "Movie", "tmdb"
	}
	start := (page - 1) * pageSize
	data, err := r.jellyfin.SearchItems(ctx, title, itemType, start, pageSize)
	if err != nil {
		return searchResult{}, err
	}
	if data.StartIndex != start || len(data.Items) > pageSize || data.TotalRecordCount < 0 ||
		(len(data.Items) > 0 && start+len(data.Items) > data.TotalRecordCount) ||
		(len(data.Items) == 0 && start < data.TotalRecordCount) {
		return searchResult{}, fmt.Errorf("invalid Jellyfin search pagination")
	}
	items := make([]titleMatch, 0, len(data.Items))
	for _, item := range data.Items {
		if item.ID == "" || item.Name == "" || !strings.EqualFold(item.Type, itemType) {
			return searchResult{}, fmt.Errorf("invalid Jellyfin title search result")
		}
		match := "provider_search"
		if normalizeTitle(item.Name) == normalizeTitle(title) {
			match = "exact"
		} else if strings.Contains(normalizeTitle(item.Name), normalizeTitle(title)) {
			match = "partial"
		}
		externalID := ""
		for key, value := range item.ProviderIDs {
			if strings.EqualFold(key, provider) {
				externalID = r.text(value)
				break
			}
		}
		items = append(items, titleMatch{ID: r.text(item.ID), Title: r.text(item.Name), Year: item.Year, ExternalID: externalID, Match: match})
	}
	hasMore := start+len(items) < data.TotalRecordCount
	outcome := obs.Complete
	if page != 1 || hasMore {
		outcome = obs.Partial
	}
	return searchResult{Source: "jellyfin", Status: "ok", Outcome: outcome, Total: &data.TotalRecordCount, HasMore: &hasMore, Items: items}, nil
}
