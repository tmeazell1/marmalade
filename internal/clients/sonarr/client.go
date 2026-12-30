package sonarr

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tmeazell1/marmalade/internal/clients/api"
	"github.com/tmeazell1/marmalade/internal/clients/arr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type Client struct {
	*arr.Client
	api *api.Client
}

func New(service config.Service, http *httpclient.Client) (*Client, error) {
	client, err := api.New("Sonarr", service, http, api.APIKeyHeader)
	if err != nil {
		return nil, err
	}
	return &Client{Client: arr.New(client), api: client}, nil
}

type Statistics struct {
	EpisodeFileCount  int `json:"episodeFileCount"`
	EpisodeCount      int `json:"episodeCount"`
	TotalEpisodeCount int `json:"totalEpisodeCount"`
}

type Season struct {
	SeasonNumber int        `json:"seasonNumber"`
	Monitored    bool       `json:"monitored"`
	Statistics   Statistics `json:"statistics"`
}

type Series struct {
	ID              int    `json:"id"`
	Title           string `json:"title"`
	TVDBID          int    `json:"tvdbId"`
	Year            int    `json:"year"`
	AlternateTitles []struct {
		Title string `json:"title"`
	} `json:"alternateTitles"`
	Path       string     `json:"path"`
	Monitored  bool       `json:"monitored"`
	Statistics Statistics `json:"statistics"`
	Seasons    []Season   `json:"seasons"`
}

type Episode struct {
	ID            int    `json:"id"`
	SeriesID      int    `json:"seriesId"`
	SeasonNumber  int    `json:"seasonNumber"`
	EpisodeNumber int    `json:"episodeNumber"`
	Title         string `json:"title"`
	HasFile       bool   `json:"hasFile"`
	EpisodeFileID int    `json:"episodeFileId"`
	Monitored     bool   `json:"monitored"`
	AirDate       string `json:"airDate"`
}

type QualityProfile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type RootFolder struct {
	ID         int    `json:"id"`
	Path       string `json:"path"`
	Accessible *bool  `json:"accessible"`
}

type SeriesAddCandidate struct {
	Title      string `json:"title"`
	TVDBID     int    `json:"tvdbId"`
	Year       int    `json:"year"`
	SeriesType string `json:"seriesType"`
	Seasons    []struct {
		Number *int `json:"seasonNumber"`
	} `json:"seasons"`
}

func (c *Client) Series(ctx context.Context) ([]Series, error) {
	var result []Series
	err := c.api.GetJSON(ctx, "/api/v3/series", nil, &result)
	return result, err
}

// LookupSeries asks Sonarr's external catalog for candidates; it does not add them.
func (c *Client) LookupSeries(ctx context.Context, title string) ([]Series, error) {
	title = strings.TrimSpace(title)
	if title == "" || !utf8.ValidString(title) || utf8.RuneCountInString(title) > 128 ||
		strings.IndexFunc(title, unicode.IsControl) >= 0 {
		return nil, fmt.Errorf("invalid series title")
	}
	var result []Series
	if err := c.api.GetJSON(ctx, "/api/v3/series/lookup", url.Values{"term": {title}}, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *Client) LookupSeriesByTVDBID(ctx context.Context, id int) ([]SeriesAddCandidate, error) {
	if id <= 0 {
		return nil, fmt.Errorf("TVDB ID must be positive")
	}
	var result []SeriesAddCandidate
	if err := c.api.GetJSON(ctx, "/api/v3/series/lookup", url.Values{"term": {"tvdb:" + strconv.Itoa(id)}}, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *Client) QualityProfiles(ctx context.Context) ([]QualityProfile, error) {
	var result []QualityProfile
	if err := c.api.GetJSON(ctx, "/api/v3/qualityprofile", nil, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *Client) RootFolders(ctx context.Context) ([]RootFolder, error) {
	var result []RootFolder
	if err := c.api.GetJSON(ctx, "/api/v3/rootfolder", nil, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *Client) Episodes(ctx context.Context, seriesID int) ([]Episode, error) {
	if seriesID < 1 {
		return nil, fmt.Errorf("series ID must be positive")
	}
	var result []Episode
	query := url.Values{"seriesId": {strconv.Itoa(seriesID)}}
	err := c.api.GetJSON(ctx, "/api/v3/episode", query, &result)
	return result, err
}

func (c *Client) Missing(ctx context.Context, page, pageSize int) (arr.Page[Episode], error) {
	var result arr.Page[Episode]
	query, err := api.Page(page, pageSize)
	if err != nil {
		return result, err
	}
	if err := c.api.GetJSON(ctx, "/api/v3/wanted/missing", query, &result); err != nil {
		return result, err
	}
	if result.Records == nil {
		return result, fmt.Errorf("invalid missing episodes response")
	}
	return result, nil
}
