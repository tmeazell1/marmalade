package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/tmeazell1/marmalade/internal/clients/arr"
	"github.com/tmeazell1/marmalade/internal/obs"
)

const pageSize = 20

const serviceSchema = `{"type":"object","properties":{"service":{"type":"string","enum":["sonarr","radarr","prowlarr","jellyfin","sabnzbd","qbittorrent"]}},"required":["service"],"additionalProperties":false}`
const downloadSchema = `{"type":"object","properties":{"service":{"type":"string","enum":["sonarr","radarr","sabnzbd","qbittorrent"]},"page":{"type":"integer","minimum":1,"maximum":1000000}},"required":["service","page"],"additionalProperties":false}`
const failedSchema = `{"type":"object","properties":{"service":{"type":"string","enum":["sabnzbd","qbittorrent"]},"page":{"type":"integer","minimum":1,"maximum":1000000}},"required":["service","page"],"additionalProperties":false}`
const missingSchema = `{"type":"object","properties":{"page":{"type":"integer","minimum":1,"maximum":1000000}},"required":["page"],"additionalProperties":false}`
const diskSchema = `{"type":"object","properties":{"service":{"type":"string","enum":["sonarr","radarr"]}},"required":["service"],"additionalProperties":false}`
const compareSchema = `{"type":"object","properties":{"media_type":{"type":"string","enum":["series","movie"]},"external_id":{"type":"integer","minimum":1}},"required":["media_type","external_id"],"additionalProperties":false}`
const episodeSchema = `{"type":"object","properties":{"series_id":{"type":"integer","minimum":1},"page":{"type":"integer","minimum":1,"maximum":1000000}},"required":["series_id","page"],"additionalProperties":false}`
const jellyEpisodesSchema = `{"type":"object","properties":{"series_id":{"type":"string","minLength":1,"maxLength":128},"page":{"type":"integer","minimum":1,"maximum":1000000}},"required":["series_id","page"],"additionalProperties":false}`
const searchTitlesSchema = `{"type":"object","properties":{"media_type":{"type":"string","enum":["series","movie"]},"title":{"type":"string","minLength":1,"maxLength":128},"page":{"type":"integer","minimum":1,"maximum":1000000}},"required":["media_type","title","page"],"additionalProperties":false}`
const lookupSeriesSchema = `{"type":"object","properties":{"title":{"type":"string","minLength":1,"maxLength":128},"page":{"type":"integer","minimum":1,"maximum":1000000}},"required":["title","page"],"additionalProperties":false}`
const seasonEpisodesSchema = `{"type":"object","properties":{"service":{"type":"string","enum":["sonarr","jellyfin"]},"series_id":{"type":"string","minLength":1,"maxLength":128},"season":{"type":"integer","minimum":0,"maximum":10000},"page":{"type":"integer","minimum":1,"maximum":1000000}},"required":["service","series_id","season","page"],"additionalProperties":false}`

func (r *Registry) register() error {
	return r.add(TierRead, map[string]entry{
		"get_service_health":       {Definition{"get_service_health", "Get service health or connectivity; a reachable service is not necessarily healthy.", json.RawMessage(serviceSchema)}, r.serviceHealth},
		"get_download_queue":       {Definition{"get_download_queue", "Get one page of download queue items.", json.RawMessage(downloadSchema)}, r.downloadQueue},
		"get_failed_downloads":     {Definition{"get_failed_downloads", "Get failed downloads from one history page or qBittorrent's current torrents; results are not exhaustive if more pages exist.", json.RawMessage(failedSchema)}, r.failedDownloads},
		"get_missing_media":        {Definition{"get_missing_media", "Get one page of episodes missing according to Sonarr.", json.RawMessage(missingSchema)}, r.missingMedia},
		"get_disk_status":          {Definition{"get_disk_status", "Get disk free and total bytes reported by Sonarr or Radarr. These describe server disks, not the account's storage allowance.", json.RawMessage(diskSchema)}, r.diskStatus},
		"get_storage_space":        {Definition{"get_storage_space", "Get how much storage space is available on the household's account quota. Use this first when asked how much space is free, left, or used.", json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}, r.storageSpace},
		"compare_library_item":     {Definition{"compare_library_item", "Compare a series by TVDB ID or a movie by TMDB ID with Jellyfin; an incomplete scan cannot establish absence.", json.RawMessage(compareSchema)}, r.compareLibrary},
		"get_indexer_status":       {Definition{"get_indexer_status", "Get one page of Prowlarr indexers and reported failure/disable status.", json.RawMessage(missingSchema)}, r.indexerStatus},
		"get_series_episodes":      {Definition{"get_series_episodes", "Get one page of Sonarr episodes for a Sonarr series ID.", json.RawMessage(episodeSchema)}, r.seriesEpisodes},
		"get_jellyfin_episodes":    {Definition{"get_jellyfin_episodes", "Get one page of Jellyfin episodes for a Jellyfin series ID.", json.RawMessage(jellyEpisodesSchema)}, r.jellyfinEpisodes},
		"search_titles":            {Definition{"search_titles", "Search Sonarr and Jellyfin for a series title, or Radarr and Jellyfin for a movie title. Returns per-service matches and pagination; service errors or no match do not prove absence. IDs belong to their reported service.", json.RawMessage(searchTitlesSchema)}, r.searchTitles},
		"lookup_series_candidates": {Definition{"lookup_series_candidates", "Find possible series in Sonarr's external metadata catalog by title. This may contact an external provider. Results are candidates, not additions or proof of availability; never claim an action occurred.", json.RawMessage(lookupSeriesSchema)}, r.lookupSeriesCandidates},
		"get_season_episodes":      {Definition{"get_season_episodes", "Get one season of episodes by a series ID returned by the specified service. Sonarr reports files; Jellyfin lists non-missing library episodes. Paginated.", json.RawMessage(seasonEpisodesSchema)}, r.seasonEpisodes},
	})
}

type serviceArgs struct {
	Service string `json:"service"`
}

type pageArgs struct {
	Service string `json:"service"`
	Page    int    `json:"page"`
}

func validPage(page int) bool { return page >= 1 && page <= 1000000 }

type healthItem struct {
	Source  string `json:"source"`
	Type    string `json:"type"`
	Message string `json:"message"`
}

func (r *Registry) healthEntries(items []arr.Health) any {
	result := make([]healthItem, 0, min(len(items), pageSize))
	for _, item := range items {
		if len(result) == pageSize {
			break
		}
		result = append(result, healthItem{r.text(item.Source), r.text(item.Type), r.text(item.Message)})
	}
	return struct {
		Kind      string       `json:"kind"`
		Items     []healthItem `json:"items"`
		Total     int          `json:"total"`
		Truncated bool         `json:"truncated"`
	}{"reported_health", result, len(items), len(items) > len(result)}
}

func (r *Registry) text(value string) string { return bounded(r.Redact(value)) }

func (r *Registry) serviceHealth(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[serviceArgs](raw)
	if err != nil {
		return nil, err
	}
	var data any
	status := obs.Complete
	switch args.Service {
	case "sonarr":
		v, err := r.sonarr.Health(ctx)
		if err != nil {
			return nil, err
		}
		data = r.healthEntries(v)
		if len(v) > pageSize {
			status = obs.Partial
		}
	case "radarr":
		v, err := r.radarr.Health(ctx)
		if err != nil {
			return nil, err
		}
		data = r.healthEntries(v)
		if len(v) > pageSize {
			status = obs.Partial
		}
	case "prowlarr":
		v, err := r.prowlarr.Health(ctx)
		if err != nil {
			return nil, err
		}
		data = r.healthEntries(v)
		if len(v) > pageSize {
			status = obs.Partial
		}
	case "jellyfin":
		v, err := r.jellyfin.SystemInfo(ctx)
		if err != nil {
			return nil, err
		}
		data = map[string]any{"kind": "connectivity_only", "version": r.text(v.Version)}
	case "qbittorrent":
		v, err := r.qbittorrent.Version(ctx)
		if err != nil {
			return nil, err
		}
		data = map[string]any{"kind": "connectivity_only", "version": r.text(v)}
	case "sabnzbd":
		v, err := r.sabnzbd.Queue(ctx, 0, 1)
		if err != nil {
			return nil, err
		}
		data = map[string]any{"kind": "queue_status", "status": r.text(v.Status), "paused": v.Paused}
	default:
		return nil, fmt.Errorf("invalid service")
	}
	return observedStatus(args.Service, data, status), nil
}

type queueItem struct {
	ID                string   `json:"id"`
	Title             string   `json:"title"`
	Status            string   `json:"status"`
	State             string   `json:"state,omitempty"`
	Messages          []string `json:"messages,omitempty"`
	MessagesTruncated bool     `json:"messages_truncated,omitempty"`
	Failure           string   `json:"failure,omitempty"`
	Progress          *float64 `json:"progress,omitempty"`
}

type pageResult struct {
	Page    int         `json:"page"`
	Scanned int         `json:"scanned"`
	Total   int         `json:"total"`
	HasMore bool        `json:"has_more"`
	Items   []queueItem `json:"items"`
}

func (r *Registry) arrQueue(ctx context.Context, service string, page int) (pageResult, error) {
	var data arr.Page[arr.QueueItem]
	var err error
	if service == "sonarr" {
		data, err = r.sonarr.Queue(ctx, page, pageSize)
	} else {
		data, err = r.radarr.Queue(ctx, page, pageSize)
	}
	if err != nil {
		return pageResult{}, err
	}
	items := make([]queueItem, 0, min(pageSize, len(data.Records)))
	for _, item := range data.Records {
		if len(items) == pageSize {
			break
		}
		current := queueItem{ID: strconv.Itoa(item.ID), Title: r.text(item.Title), Status: r.text(item.Status), State: r.text(item.TrackedDownloadState)}
		for _, group := range item.StatusMessages {
			for _, message := range group.Messages {
				if len(current.Messages) == 3 {
					current.MessagesTruncated = true
					break
				}
				current.Messages = append(current.Messages, r.text(message))
			}
			if current.MessagesTruncated {
				break
			}
		}
		items = append(items, current)
	}
	start := (page - 1) * pageSize
	return pageResult{page, len(items), data.TotalRecords, start+len(items) < data.TotalRecords, items}, nil
}

func (r *Registry) downloadQueue(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[pageArgs](raw)
	if err != nil || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	var data pageResult
	start := (args.Page - 1) * pageSize
	switch args.Service {
	case "sonarr", "radarr":
		data, err = r.arrQueue(ctx, args.Service, args.Page)
	case "sabnzbd":
		var queueErr error
		queue, queueErr := r.sabnzbd.Queue(ctx, start, pageSize)
		if queueErr != nil {
			return nil, queueErr
		}
		items := make([]queueItem, 0, min(len(queue.Slots), pageSize))
		for _, slot := range queue.Slots {
			if len(items) == pageSize {
				break
			}
			items = append(items, queueItem{ID: r.text(slot.ID), Title: r.text(slot.Filename), Status: r.text(slot.Status)})
		}
		data = pageResult{args.Page, len(items), queue.TotalSlots, start+len(items) < queue.TotalSlots, items}
	case "qbittorrent":
		var torrentsErr error
		torrents, torrentsErr := r.qbittorrent.Torrents(ctx)
		if torrentsErr != nil {
			return nil, torrentsErr
		}
		items := make([]queueItem, 0, pageSize)
		for i := start; i < len(torrents) && len(items) < pageSize; i++ {
			item := torrents[i]
			progress := item.Progress
			items = append(items, queueItem{ID: r.text(item.Hash), Title: r.text(item.Name), Status: r.text(item.State), Progress: &progress})
		}
		data = pageResult{args.Page, len(items), len(torrents), start+len(items) < len(torrents), items}
	default:
		return nil, fmt.Errorf("invalid service")
	}
	if err != nil {
		return nil, err
	}
	truncated := false
	for _, item := range data.Items {
		truncated = truncated || item.MessagesTruncated
	}
	return observedPage(args.Service, data, data.Page, data.HasMore, truncated), nil
}

func (r *Registry) failedDownloads(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[pageArgs](raw)
	if err != nil || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	start := (args.Page - 1) * pageSize
	data := pageResult{Page: args.Page, Items: []queueItem{}}
	switch args.Service {
	case "sabnzbd":
		history, err := r.sabnzbd.History(ctx, start, pageSize)
		if err != nil {
			return nil, err
		}
		data.Total, data.Scanned = history.TotalSlots, len(history.Slots)
		data.HasMore = start+data.Scanned < data.Total
		for i, item := range history.Slots {
			if i == pageSize {
				data.Scanned = pageSize
				data.HasMore = true
				break
			}
			if strings.EqualFold(item.Status, "failed") {
				data.Items = append(data.Items, queueItem{ID: r.text(item.ID), Title: r.text(item.Name), Status: r.text(item.Status), Failure: r.text(item.FailMessage)})
			}
		}
	case "qbittorrent":
		torrents, err := r.qbittorrent.Torrents(ctx)
		if err != nil {
			return nil, err
		}
		data.Total = len(torrents)
		for i := start; i < len(torrents) && data.Scanned < pageSize; i++ {
			item := torrents[i]
			data.Scanned++
			if item.State == "error" || item.State == "missingFiles" {
				data.Items = append(data.Items, queueItem{ID: r.text(item.Hash), Title: r.text(item.Name), Status: r.text(item.State)})
			}
		}
		data.HasMore = start+data.Scanned < data.Total
	default:
		return nil, fmt.Errorf("invalid service")
	}
	return observedPage(args.Service, data, data.Page, data.HasMore, false), nil
}

func (r *Registry) missingMedia(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[struct {
		Page int `json:"page"`
	}](raw)
	if err != nil || !validPage(args.Page) {
		return nil, fmt.Errorf("invalid tool arguments")
	}
	data, err := r.sonarr.Missing(ctx, args.Page, pageSize)
	if err != nil {
		return nil, err
	}
	type episode struct {
		ID       int    `json:"id"`
		SeriesID int    `json:"series_id"`
		Season   int    `json:"season"`
		Number   int    `json:"episode"`
		Title    string `json:"title"`
		AirDate  string `json:"air_date"`
	}
	items := make([]episode, 0, min(pageSize, len(data.Records)))
	for _, item := range data.Records {
		if len(items) == pageSize {
			break
		}
		items = append(items, episode{item.ID, item.SeriesID, item.SeasonNumber, item.EpisodeNumber, r.text(item.Title), r.text(item.AirDate)})
	}
	hasMore := (args.Page-1)*pageSize+len(items) < data.TotalRecords
	return observedPage("sonarr", struct {
		Page    int       `json:"page"`
		Total   int       `json:"total"`
		HasMore bool      `json:"has_more"`
		Items   []episode `json:"items"`
	}{args.Page, data.TotalRecords, hasMore, items}, args.Page, hasMore, false), nil
}

func (r *Registry) diskStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decode[serviceArgs](raw)
	if err != nil {
		return nil, err
	}
	var disks []arr.DiskSpace
	switch args.Service {
	case "sonarr":
		disks, err = r.sonarr.DiskSpace(ctx)
	case "radarr":
		disks, err = r.radarr.DiskSpace(ctx)
	default:
		return nil, fmt.Errorf("invalid service")
	}
	if err != nil {
		return nil, err
	}
	type disk struct {
		Path       string `json:"path"`
		FreeBytes  int64  `json:"free_bytes"`
		TotalBytes int64  `json:"total_bytes"`
	}
	items := make([]disk, 0, min(pageSize, len(disks)))
	for _, item := range disks {
		if len(items) == pageSize {
			break
		}
		items = append(items, disk{r.text(item.Path), item.FreeSpace, item.TotalSpace})
	}
	status := obs.Complete
	if len(disks) > len(items) {
		status = obs.Partial
	}
	return observedStatus(args.Service, struct {
		Items     []disk `json:"items"`
		Total     int    `json:"total"`
		Truncated bool   `json:"truncated"`
	}{items, len(disks), len(disks) > len(items)}, status), nil
}
