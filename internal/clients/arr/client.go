package arr

import (
	"context"
	"fmt"

	"github.com/tmeazell1/marmalade/internal/clients/api"
)

type Client struct {
	api *api.Client
}

func New(client *api.Client) *Client {
	return &Client{api: client}
}

func (c *Client) SystemStatus(ctx context.Context) (SystemStatus, error) {
	var status SystemStatus
	if err := c.api.GetJSON(ctx, "/api/v3/system/status", nil, &status); err != nil {
		return status, err
	}
	if status.Version == "" {
		return status, fmt.Errorf("invalid system status response")
	}
	return status, nil
}

func (c *Client) Health(ctx context.Context) ([]Health, error) {
	var result []Health
	err := c.api.GetJSON(ctx, "/api/v3/health", nil, &result)
	return result, err
}

func (c *Client) DiskSpace(ctx context.Context) ([]DiskSpace, error) {
	var result []DiskSpace
	err := c.api.GetJSON(ctx, "/api/v3/diskspace", nil, &result)
	return result, err
}

func (c *Client) Queue(ctx context.Context, page, pageSize int) (Page[QueueItem], error) {
	var result Page[QueueItem]
	query, err := api.Page(page, pageSize)
	if err != nil {
		return result, err
	}
	if err := c.api.GetJSON(ctx, "/api/v3/queue", query, &result); err != nil {
		return result, err
	}
	if result.Records == nil {
		return result, fmt.Errorf("invalid queue response")
	}
	return result, nil
}
