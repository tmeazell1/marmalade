package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/tmeazell1/marmalade/internal/obs"
)

type libraryItem struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	HasFile   *bool  `json:"has_file,omitempty"`
	Monitored *bool  `json:"monitored,omitempty"`
}

func (r *Registry) compareLibrary(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		MediaType  string `json:"media_type"`
		ExternalID int    `json:"external_id"`
	}](raw)
	if err != nil || args.ExternalID < 1 || (args.MediaType != "series" && args.MediaType != "movie") {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	arrItems := make([]libraryItem, 0)
	arrMatches := 0
	source, providerID, jellyType := "sonarr", "tvdb", "Series"
	if args.MediaType == "series" {
		series, err := r.sonarr.Series(ctx)
		if err != nil {
			return nil, err
		}
		for _, item := range series {
			if item.TVDBID == args.ExternalID {
				arrMatches++
				if len(arrItems) < pageSize {
					hasFile := item.Statistics.EpisodeFileCount > 0
					monitored := item.Monitored
					arrItems = append(arrItems, libraryItem{ID: strconv.Itoa(item.ID), Title: r.text(item.Title), HasFile: &hasFile, Monitored: &monitored})
				}
			}
		}
	} else {
		source, providerID, jellyType = "radarr", "tmdb", "Movie"
		movies, err := r.radarr.Movies(ctx)
		if err != nil {
			return nil, err
		}
		for _, item := range movies {
			if item.TMDBID == args.ExternalID {
				arrMatches++
				if len(arrItems) < pageSize {
					hasFile, monitored := item.HasFile, item.Monitored
					arrItems = append(arrItems, libraryItem{ID: strconv.Itoa(item.ID), Title: r.text(item.Title), HasFile: &hasFile, Monitored: &monitored})
				}
			}
		}
	}

	const scanLimit = 500
	const batchSize = 100
	jellyItems := make([]libraryItem, 0)
	matches, scanned, total, missingID := 0, 0, 0, 0
	complete := false
	for scanned < scanLimit {
		page, err := r.jellyfin.Items(ctx, scanned, batchSize)
		if err != nil {
			return nil, err
		}
		if page.StartIndex != scanned || page.TotalRecordCount < 0 || len(page.Items) > batchSize ||
			(len(page.Items) > 0 && scanned+len(page.Items) > page.TotalRecordCount) {
			return nil, fmt.Errorf("invalid Jellyfin comparison pagination")
		}
		total = page.TotalRecordCount
		for _, item := range page.Items {
			if scanned == scanLimit {
				break
			}
			scanned++
			if !strings.EqualFold(item.Type, jellyType) {
				continue
			}
			hasID := false
			for key, value := range item.ProviderIDs {
				if strings.EqualFold(key, providerID) && value != "" {
					hasID = true
				}
				if strings.EqualFold(key, providerID) && value == strconv.Itoa(args.ExternalID) {
					matches++
					if len(jellyItems) < pageSize {
						jellyItems = append(jellyItems, libraryItem{ID: r.text(item.ID), Title: r.text(item.Name)})
					}
					break
				}
			}
			if !hasID {
				missingID++
			}
		}
		if scanned >= total {
			complete = true
			break
		}
		if len(page.Items) == 0 {
			break
		}
	}
	status := obs.Complete
	if !complete || missingID > 0 || arrMatches > len(arrItems) || matches > len(jellyItems) {
		status = obs.Partial
	}
	return observedStatus(source+"+jellyfin", struct {
		MediaType       string        `json:"media_type"`
		ExternalID      int           `json:"external_id"`
		ArrMatches      int           `json:"arr_matches"`
		ArrItems        []libraryItem `json:"arr_items"`
		JellyfinMatches int           `json:"jellyfin_matches"`
		JellyfinItems   []libraryItem `json:"jellyfin_items"`
		JellyfinScanned int           `json:"jellyfin_scanned"`
		JellyfinTotal   int           `json:"jellyfin_total"`
		MissingID       int           `json:"jellyfin_items_without_external_id"`
		ScanComplete    bool          `json:"jellyfin_scan_complete"`
	}{
		args.MediaType, args.ExternalID, arrMatches, arrItems,
		matches, jellyItems, scanned, total, missingID, complete,
	}, status), nil
}
