package prowlarr

import (
	"context"

	"github.com/tmeazell1/marmalade/internal/clients/api"
	"github.com/tmeazell1/marmalade/internal/clients/arr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type Client struct{ api *api.Client }

func New(service config.Service, http *httpclient.Client) (*Client, error) {
	client, err := api.New("Prowlarr", service, http, api.APIKeyHeader)
	if err != nil {
		return nil, err
	}
	return &Client{api: client}, nil
}

type Indexer struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Enable   bool   `json:"enable"`
	Protocol string `json:"protocol"`
}

type IndexerStatus struct {
	IndexerID         int    `json:"indexerId"`
	DisabledTill      string `json:"disabledTill"`
	MostRecentFailure string `json:"mostRecentFailure"`
	InitialFailure    string `json:"initialFailure"`
}

func (c *Client) Health(ctx context.Context) ([]arr.Health, error) {
	var result []arr.Health
	err := c.api.GetJSON(ctx, "/api/v1/health", nil, &result)
	return result, err
}

func (c *Client) Indexers(ctx context.Context) ([]Indexer, error) {
	var result []Indexer
	err := c.api.GetJSON(ctx, "/api/v1/indexer", nil, &result)
	return result, err
}

func (c *Client) IndexerStatuses(ctx context.Context) ([]IndexerStatus, error) {
	var result []IndexerStatus
	err := c.api.GetJSON(ctx, "/api/v1/indexerstatus", nil, &result)
	return result, err
}
