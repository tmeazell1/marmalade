package jellyfin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/tmeazell1/marmalade/internal/clients/api"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type Client struct{ api *api.Client }

func New(service config.Service, http *httpclient.Client) (*Client, error) {
	client, err := api.New("Jellyfin", service, http, api.JellyfinToken)
	if err != nil {
		return nil, err
	}
	return &Client{api: client}, nil
}

type SystemInfo struct {
	ServerName string `json:"ServerName"`
	Version    string `json:"Version"`
	ID         string `json:"Id"`
}

type Item struct {
	ID            string            `json:"Id"`
	Name          string            `json:"Name"`
	Type          string            `json:"Type"`
	Year          int               `json:"ProductionYear"`
	Path          string            `json:"Path"`
	ProviderIDs   map[string]string `json:"ProviderIds"`
	SeriesID      string            `json:"SeriesId"`
	SeriesName    string            `json:"SeriesName"`
	SeasonNumber  *int              `json:"ParentIndexNumber"`
	EpisodeNumber *int              `json:"IndexNumber"`
	// EpisodeNumberEnd is set for multi-episode files, such as S01E01-E02.
	EpisodeNumberEnd *int `json:"IndexNumberEnd"`
}

type Page struct {
	Items            []Item `json:"Items"`
	TotalRecordCount int    `json:"TotalRecordCount"`
	StartIndex       int    `json:"StartIndex"`
}

var itemIDPattern = regexp.MustCompile(`^(?:[0-9A-Fa-f]{32}|[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12})$`)

func validItemID(id string) bool {
	return itemIDPattern.MatchString(id)
}

func (p *Page) UnmarshalJSON(data []byte) error {
	var value struct {
		Items            []Item `json:"Items"`
		TotalRecordCount *int   `json:"TotalRecordCount"`
		StartIndex       int    `json:"StartIndex"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value.Items == nil || value.TotalRecordCount == nil {
		return fmt.Errorf("missing pagination fields")
	}
	*p = Page{Items: value.Items, TotalRecordCount: *value.TotalRecordCount, StartIndex: value.StartIndex}
	return nil
}

func (c *Client) SystemInfo(ctx context.Context) (SystemInfo, error) {
	var result SystemInfo
	if err := c.api.GetJSON(ctx, "/System/Info", nil, &result); err != nil {
		return result, err
	}
	if result.Version == "" {
		return result, fmt.Errorf("invalid system information response")
	}
	return result, nil
}

// Item returns one exact existing Jellyfin item using a read-only GET.
func (c *Client) Item(ctx context.Context, itemID string) (Item, error) {
	var result Item
	if !validItemID(itemID) {
		return result, fmt.Errorf("invalid Jellyfin item ID")
	}
	query := url.Values{"Ids": {itemID}, "Recursive": {"true"}, "Limit": {"2"}}
	var page Page
	if err := c.api.GetJSON(ctx, "/Items", query, &page); err != nil {
		return result, err
	}
	if page.TotalRecordCount != 1 || len(page.Items) != 1 || page.StartIndex != 0 {
		return result, fmt.Errorf("exact Jellyfin item not uniquely found")
	}
	result = page.Items[0]
	normalized := func(id string) string { return strings.ToLower(strings.ReplaceAll(id, "-", "")) }
	if !validItemID(result.ID) || normalized(result.ID) != normalized(itemID) || result.Type == "" {
		return result, fmt.Errorf("invalid exact Jellyfin item response")
	}
	return result, nil
}

type RefreshOptions struct {
	MetadataRefreshMode string
	ImageRefreshMode    string
	ReplaceAllMetadata  bool
	ReplaceAllImages    bool
	RegenerateTrickplay bool
}

// RefreshItem sends the narrowly scoped metadata refresh POST. It does not
// retry and returns errors for definite and ambiguous outcomes to the caller.
func (c *Client) RefreshItem(ctx context.Context, itemID string, options RefreshOptions) (int, error) {
	if !validItemID(itemID) ||
		options.MetadataRefreshMode != "Default" ||
		options.ImageRefreshMode != "None" ||
		options.ReplaceAllMetadata ||
		options.ReplaceAllImages ||
		options.RegenerateTrickplay {
		return 0, fmt.Errorf("invalid Jellyfin refresh proposal")
	}
	query := url.Values{
		"metadataRefreshMode": {options.MetadataRefreshMode},
		"imageRefreshMode":    {options.ImageRefreshMode},
		"replaceAllMetadata":  {"false"},
		"replaceAllImages":    {"false"},
		"regenerateTrickplay": {"false"},
	}
	status, _, err := c.api.PostStatus(ctx, "/Items/"+itemID+"/Refresh", query, nil)
	return status, err
}

func (c *Client) Items(ctx context.Context, start, limit int) (Page, error) {
	var result Page
	query, err := api.Offset(start, limit, "startIndex", "limit")
	if err != nil {
		return result, err
	}
	query.Set("IncludeItemTypes", "Series,Movie")
	query.Set("Recursive", "true")
	query.Set("Fields", "ProviderIds,Path")
	if err := c.api.GetJSON(ctx, "/Items", query, &result); err != nil {
		return result, err
	}
	if result.Items == nil {
		return result, fmt.Errorf("invalid items response")
	}
	return result, nil
}

// SearchItems returns one page of Jellyfin's title-search results.
func (c *Client) SearchItems(ctx context.Context, title, mediaType string, start, limit int) (Page, error) {
	var result Page
	if strings.TrimSpace(title) == "" || (mediaType != "Series" && mediaType != "Movie") {
		return result, fmt.Errorf("invalid item search")
	}
	query, err := api.Offset(start, limit, "startIndex", "limit")
	if err != nil {
		return result, err
	}
	query.Set("IncludeItemTypes", mediaType)
	query.Set("Recursive", "true")
	query.Set("Fields", "ProviderIds")
	query.Set("SearchTerm", title)
	if err := c.api.GetJSON(ctx, "/Items", query, &result); err != nil {
		return result, err
	}
	return result, nil
}

func (c *Client) Episodes(ctx context.Context, seriesID string, start, limit int) (Page, error) {
	return c.episodes(ctx, seriesID, start, limit, nil)
}

// SeasonEpisodes returns one page of non-missing episodes for a season.
func (c *Client) SeasonEpisodes(ctx context.Context, seriesID string, season, start, limit int) (Page, error) {
	if season < 0 {
		return Page{}, fmt.Errorf("season must be nonnegative")
	}
	return c.episodes(ctx, seriesID, start, limit, &season)
}

// LibraryEpisodes returns one page of non-missing episodes across all seasons.
func (c *Client) LibraryEpisodes(ctx context.Context, seriesID string, start, limit int) (Page, error) {
	all := -1
	return c.episodes(ctx, seriesID, start, limit, &all)
}

// episodes filters to non-missing items when season is non-nil; a negative season means all seasons.
func (c *Client) episodes(ctx context.Context, seriesID string, start, limit int, season *int) (Page, error) {
	var result Page
	if len(seriesID) == 0 || len(seriesID) > 128 || strings.Trim(seriesID, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
		return result, fmt.Errorf("invalid series ID")
	}
	query, err := api.Offset(start, limit, "startIndex", "limit")
	if err != nil {
		return result, err
	}
	if season != nil {
		if *season >= 0 {
			query.Set("season", strconv.Itoa(*season))
		}
		query.Set("isMissing", "false")
	}
	if err := c.api.GetJSON(ctx, "/Shows/"+seriesID+"/Episodes", query, &result); err != nil {
		return result, err
	}
	if result.Items == nil {
		return result, fmt.Errorf("invalid episodes response")
	}
	return result, nil
}
