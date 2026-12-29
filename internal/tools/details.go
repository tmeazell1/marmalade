package tools

import (
	"context"
	"encoding/json"
	"fmt"
)

func (r *Registry) indexerStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		Page int `json:"page"`
	}](raw)
	if err != nil || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	indexers, err := r.prowlarr.Indexers(ctx)
	if err != nil {
		return nil, err
	}
	statuses, err := r.prowlarr.IndexerStatuses(ctx)
	if err != nil {
		return nil, err
	}
	type indexer struct {
		ID              int    `json:"id"`
		Name            string `json:"name"`
		Enabled         bool   `json:"enabled"`
		StatusAvailable bool   `json:"status_available"`
		DisabledUntil   string `json:"disabled_until,omitempty"`
		RecentFailure   string `json:"recent_failure,omitempty"`
	}
	items := make([]indexer, 0, pageSize)
	start := (args.Page - 1) * pageSize
	for i := start; i < len(indexers) && len(items) < pageSize; i++ {
		current := indexers[i]
		item := indexer{ID: current.ID, Name: r.text(current.Name), Enabled: current.Enable}
		for _, status := range statuses {
			if status.IndexerID == current.ID {
				item.StatusAvailable = true
				item.DisabledUntil = r.text(status.DisabledTill)
				item.RecentFailure = r.text(status.MostRecentFailure)
				break
			}
		}
		items = append(items, item)
	}
	hasMore := start+len(items) < len(indexers)
	return observedPage("prowlarr", struct {
		Page    int       `json:"page"`
		Total   int       `json:"total"`
		HasMore bool      `json:"has_more"`
		Items   []indexer `json:"items"`
	}{args.Page, len(indexers), hasMore, items}, args.Page, hasMore, false), nil
}

func (r *Registry) seriesEpisodes(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		SeriesID int `json:"series_id"`
		Page     int `json:"page"`
	}](raw)
	if err != nil || args.SeriesID < 1 || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	episodes, err := r.sonarr.Episodes(ctx, args.SeriesID)
	if err != nil {
		return nil, err
	}
	type episode struct {
		ID        int    `json:"id"`
		Season    int    `json:"season"`
		Number    int    `json:"episode"`
		Title     string `json:"title"`
		HasFile   bool   `json:"has_file"`
		Monitored bool   `json:"monitored"`
	}
	items := make([]episode, 0, pageSize)
	start := (args.Page - 1) * pageSize
	for i := start; i < len(episodes) && len(items) < pageSize; i++ {
		e := episodes[i]
		items = append(items, episode{e.ID, e.SeasonNumber, e.EpisodeNumber, r.text(e.Title), e.HasFile, e.Monitored})
	}
	hasMore := start+len(items) < len(episodes)
	return observedPage("sonarr", struct {
		SeriesID int       `json:"series_id"`
		Page     int       `json:"page"`
		Total    int       `json:"total"`
		HasMore  bool      `json:"has_more"`
		Items    []episode `json:"items"`
	}{args.SeriesID, args.Page, len(episodes), hasMore, items}, args.Page, hasMore, false), nil
}

func (r *Registry) jellyfinEpisodes(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		SeriesID string `json:"series_id"`
		Page     int    `json:"page"`
	}](raw)
	if err != nil || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	start := (args.Page - 1) * pageSize
	data, err := r.jellyfin.Episodes(ctx, args.SeriesID, start, pageSize)
	if err != nil {
		return nil, err
	}
	if data.StartIndex != start {
		return nil, fmt.Errorf("unexpected Jellyfin page offset")
	}
	type episode struct {
		ID     string `json:"id"`
		Season *int   `json:"season"`
		Number *int   `json:"episode"`
		Title  string `json:"title"`
	}
	items := make([]episode, 0, min(pageSize, len(data.Items)))
	for _, item := range data.Items {
		if len(items) == pageSize {
			break
		}
		items = append(items, episode{r.text(item.ID), item.SeasonNumber, item.EpisodeNumber, r.text(item.Name)})
	}
	hasMore := start+len(items) < data.TotalRecordCount
	return observedPage("jellyfin", struct {
		SeriesID string    `json:"series_id"`
		Page     int       `json:"page"`
		Total    int       `json:"total"`
		HasMore  bool      `json:"has_more"`
		Items    []episode `json:"items"`
	}{r.text(args.SeriesID), args.Page, data.TotalRecordCount, hasMore, items}, args.Page, hasMore, false), nil
}
