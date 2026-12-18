package radarr

import (
	"context"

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
	client, err := api.New("Radarr", service, http, api.APIKeyHeader)
	if err != nil {
		return nil, err
	}
	return &Client{Client: arr.New(client), api: client}, nil
}

type Movie struct {
	ID              int    `json:"id"`
	Title           string `json:"title"`
	TMDBID          int    `json:"tmdbId"`
	AlternateTitles []struct {
		Title string `json:"title"`
	} `json:"alternateTitles"`
	Path      string `json:"path"`
	HasFile   bool   `json:"hasFile"`
	Monitored bool   `json:"monitored"`
	Year      int    `json:"year"`
}

func (c *Client) Movies(ctx context.Context) ([]Movie, error) {
	var result []Movie
	err := c.api.GetJSON(ctx, "/api/v3/movie", nil, &result)
	return result, err
}
