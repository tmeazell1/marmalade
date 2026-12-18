package qbittorrent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"

	"github.com/tmeazell1/marmalade/internal/clients/api"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

type Client struct {
	api      *api.Client
	username string
	password config.Secret
	sem      chan struct{}
	loggedIn bool
}

func New(service config.Service, httpClient *httpclient.Client) (*Client, error) {
	if httpClient == nil || httpClient.HTTP == nil {
		return nil, fmt.Errorf("HTTP client is required")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("could not initialize authentication")
	}
	httpCopy := *httpClient.HTTP
	httpCopy.Jar = jar
	clientCopy := *httpClient
	clientCopy.HTTP = &httpCopy
	client, err := api.New("qBittorrent", service, &clientCopy, api.Password)
	if err != nil {
		return nil, err
	}
	return &Client{api: client, username: service.Username, password: service.Password, sem: make(chan struct{}, 1)}, nil
}

type Torrent struct {
	Hash          string  `json:"hash"`
	Name          string  `json:"name"`
	State         string  `json:"state"`
	Progress      float64 `json:"progress"`
	Size          int64   `json:"size"`
	Downloaded    int64   `json:"downloaded"`
	DownloadSpeed int64   `json:"dlspeed"`
	Category      string  `json:"category"`
}

func (c *Client) login(ctx context.Context) error {
	form := url.Values{"username": {c.username}, "password": {string(c.password)}}
	body, err := c.api.PostForm(ctx, "/api/v2/auth/login", form)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(body)) != "Ok." {
		return fmt.Errorf("authentication failed")
	}
	c.loggedIn = true
	return nil
}

func (c *Client) get(ctx context.Context, path string) ([]byte, error) {
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if !c.loggedIn {
		if err := c.login(ctx); err != nil {
			return nil, err
		}
	}
	body, err := c.api.Get(ctx, path, nil)
	var status *httpclient.StatusError
	if errors.As(err, &status) && status.Code == http.StatusForbidden {
		c.loggedIn = false
		if err := c.login(ctx); err != nil {
			return nil, err
		}
		return c.api.Get(ctx, path, nil)
	}
	return body, err
}

func (c *Client) Version(ctx context.Context) (string, error) {
	body, err := c.get(ctx, "/api/v2/app/version")
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(string(body))
	if version == "" || len(version) > 100 || strings.ContainsAny(version, "\r\n<>") {
		return "", fmt.Errorf("invalid version response")
	}
	return version, nil
}

func (c *Client) Torrents(ctx context.Context) ([]Torrent, error) {
	body, err := c.get(ctx, "/api/v2/torrents/info")
	if err != nil {
		return nil, err
	}
	var result []Torrent
	if err := api.DecodeJSON(body, &result); err != nil {
		return nil, err
	}
	return result, nil
}
