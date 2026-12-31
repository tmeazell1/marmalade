// Package ultra reads the account disk quota from the Ultra.cc "Ultra-API"
// script (https://docs.ultra.cc/unofficial-ssh-utilities/storagetraffic-api-endpoint).
package ultra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

// The endpoint allows two requests a minute, and each add checks twice.
const cacheFor = time.Minute

type Client struct {
	url    string
	token  config.Secret
	client *httpclient.Client
	now    func() time.Time

	mu          sync.Mutex
	free, total int64
	readAt      time.Time
}

// New expects the base URL ending in /ultra-api and the script's auth token.
func New(service config.Service, client *httpclient.Client) (*Client, error) {
	if client == nil || client.HTTP == nil {
		return nil, fmt.Errorf("HTTP client is required")
	}
	if err := service.Validate(false); err != nil {
		return nil, err
	}
	u, err := url.Parse(service.URL)
	if err != nil {
		return nil, errors.New("invalid service URL")
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme != "https" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("the URL must use HTTPS so the token is not sent in clear text")
	}
	return &Client{
		url: strings.TrimRight(service.URL, "/") + "/get-diskquota", token: service.APIKey,
		client: client, now: time.Now,
	}, nil
}

// Quota returns the free and total bytes of the account quota.
func (c *Client) Quota(ctx context.Context) (free, total int64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if age := c.now().Sub(c.readAt); !c.readAt.IsZero() && age >= 0 && age < cacheFor {
		return c.free, c.total, nil
	}
	req, err := httpclient.NewRequest(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+string(c.token))
	status, body, err := c.client.DoStatus(req, "Ultra", 1<<16)
	if err != nil {
		return 0, 0, err
	}
	if status != http.StatusOK {
		return 0, 0, &httpclient.StatusError{Code: status}
	}
	free, total, err = parseQuota(body)
	if err != nil {
		return 0, 0, err
	}
	c.free, c.total, c.readAt = free, total, c.now()
	return free, total, nil
}

func parseQuota(body []byte) (free, total int64, err error) {
	var response struct {
		Info struct {
			Used      *int64 `json:"used_storage_value"`
			UsedUnit  string `json:"used_storage_unit"`
			Total     *int64 `json:"total_storage_value"`
			TotalUnit string `json:"total_storage_unit"`
		} `json:"Storage Info"`
	}
	invalid := errors.New("unexpected quota response")
	if json.Unmarshal(body, &response) != nil {
		return 0, 0, invalid
	}
	// Compute from the raw values: the script's own total mishandles terabytes.
	toBytes := func(value *int64, unit string) (int64, bool) {
		shift := map[string]int{"K": 10, "M": 20, "G": 30, "T": 40}[unit]
		if value == nil || shift == 0 || *value < 0 || *value > math.MaxInt64>>shift {
			return 0, false
		}
		return *value << shift, true
	}
	used, usedOK := toBytes(response.Info.Used, response.Info.UsedUnit)
	total, totalOK := toBytes(response.Info.Total, response.Info.TotalUnit)
	if !usedOK || !totalOK || total == 0 {
		return 0, 0, invalid
	}
	return max(total-used, 0), total, nil
}
