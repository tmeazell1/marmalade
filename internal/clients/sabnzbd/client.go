package sabnzbd

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/tmeazell1/marmalade/internal/clients/api"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type Client struct{ api *api.Client }

func New(service config.Service, http *httpclient.Client) (*Client, error) {
	client, err := api.New("SABnzbd", service, http, api.QueryKey)
	if err != nil {
		return nil, err
	}
	return &Client{api: client}, nil
}

type Slot struct {
	ID          string `json:"nzo_id"`
	Filename    string `json:"filename"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Category    string `json:"category"`
	Percentage  string `json:"percentage"`
	Size        string `json:"size"`
	SizeLeft    string `json:"sizeleft"`
	MBLeft      string `json:"mbleft"`
	TimeLeft    string `json:"timeleft"`
	FailMessage string `json:"fail_message"`
}

type Queue struct {
	Status     string `json:"status"`
	Paused     bool   `json:"paused"`
	Start      int    `json:"start"`
	Limit      int    `json:"limit"`
	TotalSlots int    `json:"noofslots_total"`
	Slots      []Slot `json:"slots"`
}

type History struct {
	Start      int    `json:"start"`
	Limit      int    `json:"limit"`
	TotalSlots int    `json:"noofslots"`
	Slots      []Slot `json:"slots"`
}

func (q *Queue) UnmarshalJSON(data []byte) error {
	type queue Queue
	value := struct {
		*queue
		TotalSlots *int `json:"noofslots_total"`
	}{queue: (*queue)(q)}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value.TotalSlots == nil {
		return fmt.Errorf("missing queue total")
	}
	q.TotalSlots = *value.TotalSlots
	return nil
}

func (h *History) UnmarshalJSON(data []byte) error {
	type history History
	value := struct {
		*history
		TotalSlots *int `json:"noofslots"`
	}{history: (*history)(h)}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value.TotalSlots == nil {
		return fmt.Errorf("missing history total")
	}
	h.TotalSlots = *value.TotalSlots
	return nil
}

func (c *Client) Queue(ctx context.Context, start, limit int) (Queue, error) {
	var response struct {
		Queue *Queue `json:"queue"`
	}
	query, err := api.Offset(start, limit, "start", "limit")
	if err != nil {
		return Queue{}, err
	}
	query.Set("mode", "queue")
	query.Set("output", "json")
	if err := c.api.GetJSON(ctx, "/api", query, &response); err != nil {
		return Queue{}, err
	}
	if response.Queue == nil || response.Queue.Slots == nil {
		return Queue{}, fmt.Errorf("invalid queue response or SABnzbd API error")
	}
	return *response.Queue, nil
}

func (c *Client) History(ctx context.Context, start, limit int) (History, error) {
	var response struct {
		History *History `json:"history"`
	}
	query, err := api.Offset(start, limit, "start", "limit")
	if err != nil {
		return History{}, err
	}
	query.Set("mode", "history")
	query.Set("output", "json")
	if err := c.api.GetJSON(ctx, "/api", query, &response); err != nil {
		return History{}, err
	}
	if response.History == nil || response.History.Slots == nil {
		return History{}, fmt.Errorf("invalid history response or SABnzbd API error")
	}
	return *response.History, nil
}
