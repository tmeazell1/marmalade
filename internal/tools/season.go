package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

func (r *Registry) seasonEpisodes(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		Service  string `json:"service"`
		SeriesID string `json:"series_id"`
		Season   *int   `json:"season"`
		Page     int    `json:"page"`
	}](raw)
	if err != nil || (args.Service != "sonarr" && args.Service != "jellyfin") || args.SeriesID == "" ||
		args.Season == nil || *args.Season < 0 || *args.Season > 10000 || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	start := (args.Page - 1) * pageSize
	if args.Service == "sonarr" {
		id, err := strconv.Atoi(args.SeriesID)
		if err != nil || id < 1 {
			return nil, fmt.Errorf("invalid Sonarr series ID")
		}
		episodes, err := r.sonarr.Episodes(ctx, id)
		if err != nil {
			return nil, err
		}
		type episode struct {
			ID        int    `json:"id"`
			Number    int    `json:"episode"`
			Title     string `json:"title"`
			HasFile   bool   `json:"has_file"`
			Monitored bool   `json:"monitored"`
		}
		items := make([]episode, 0, pageSize)
		total, available := 0, 0
		for _, item := range episodes {
			if item.SeasonNumber != *args.Season {
				continue
			}
			if item.HasFile {
				available++
			}
			if total >= start && len(items) < pageSize {
				items = append(items, episode{item.ID, item.EpisodeNumber, r.text(item.Title), item.HasFile, item.Monitored})
			}
			total++
		}
		hasMore := start+len(items) < total
		return observedPage("sonarr", struct {
			SeriesID  int       `json:"series_id"`
			Season    int       `json:"season"`
			Page      int       `json:"page"`
			Total     int       `json:"total"`
			Available int       `json:"episodes_with_files"`
			HasMore   bool      `json:"has_more"`
			Items     []episode `json:"items"`
		}{id, *args.Season, args.Page, total, available, hasMore, items}, args.Page, hasMore, false), nil
	}
	data, err := r.jellyfin.SeasonEpisodes(ctx, args.SeriesID, *args.Season, start, pageSize)
	if err != nil {
		return nil, err
	}
	if data.StartIndex != start || len(data.Items) > pageSize || data.TotalRecordCount < 0 ||
		(len(data.Items) > 0 && start+len(data.Items) > data.TotalRecordCount) ||
		(len(data.Items) == 0 && start < data.TotalRecordCount) {
		return nil, fmt.Errorf("invalid Jellyfin season pagination")
	}
	type episode struct {
		ID     string `json:"id"`
		Number *int   `json:"episode"`
		Title  string `json:"title"`
	}
	items := make([]episode, 0, len(data.Items))
	for _, item := range data.Items {
		if item.ID == "" || item.SeasonNumber == nil || *item.SeasonNumber != *args.Season {
			return nil, fmt.Errorf("invalid Jellyfin season episode")
		}
		items = append(items, episode{r.text(item.ID), item.EpisodeNumber, r.text(item.Name)})
	}
	hasMore := start+len(items) < data.TotalRecordCount
	return observedPage("jellyfin", struct {
		SeriesID string    `json:"series_id"`
		Season   int       `json:"season"`
		Page     int       `json:"page"`
		Total    int       `json:"total"`
		HasMore  bool      `json:"has_more"`
		Items    []episode `json:"items"`
	}{r.text(args.SeriesID), *args.Season, args.Page, data.TotalRecordCount, hasMore, items}, args.Page, hasMore, false), nil
}
