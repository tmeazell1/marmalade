package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

const responseLimit = 32 << 20

type Auth int

const (
	APIKeyHeader Auth = iota
	JellyfinToken
	QueryKey
	Password
)

type Client struct {
	base   string
	name   string
	key    config.Secret
	auth   Auth
	client *httpclient.Client
}

func New(name string, service config.Service, client *httpclient.Client, auth Auth) (*Client, error) {
	if client == nil || client.HTTP == nil {
		return nil, fmt.Errorf("HTTP client is required")
	}
	if err := service.Validate(auth == Password); err != nil {
		return nil, err
	}
	return &Client{
		base: strings.TrimRight(service.URL, "/"), name: name,
		key: service.APIKey, auth: auth, client: client,
	}, nil
}

func (c *Client) request(ctx context.Context, method, path string, query url.Values, body io.Reader) ([]byte, error) {
	if query == nil {
		query = make(url.Values)
	}
	if c.auth == QueryKey {
		query.Set("apikey", string(c.key))
	}
	target := c.base + path
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	req, err := httpclient.NewRequest(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	switch c.auth {
	case APIKeyHeader:
		req.Header.Set("X-Api-Key", string(c.key))
	case JellyfinToken:
		req.Header.Set("Authorization", `MediaBrowser Token="`+string(c.key)+`"`)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return c.client.DoLimit(req, c.name, responseLimit)
}

func (c *Client) Get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	return c.request(ctx, http.MethodGet, path, query, nil)
}

func (c *Client) PostForm(ctx context.Context, path string, form url.Values) ([]byte, error) {
	return c.request(ctx, http.MethodPost, path, nil, strings.NewReader(form.Encode()))
}

func (c *Client) Post(ctx context.Context, path string, query url.Values, body io.Reader) ([]byte, error) {
	return c.request(ctx, http.MethodPost, path, query, body)
}

func (c *Client) PostStatus(ctx context.Context, path string, query url.Values, body io.Reader) (int, []byte, error) {
	return c.postStatus(ctx, path, query, body, "application/x-www-form-urlencoded")
}

func (c *Client) PostJSONStatus(ctx context.Context, path string, body io.Reader) (int, []byte, error) {
	return c.postStatus(ctx, path, nil, body, "application/json")
}

func (c *Client) postStatus(ctx context.Context, path string, query url.Values, body io.Reader, contentType string) (int, []byte, error) {
	if query == nil {
		query = make(url.Values)
	}
	target := c.base + path
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	req, err := httpclient.NewRequest(ctx, http.MethodPost, target, body)
	if err != nil {
		return 0, nil, err
	}
	switch c.auth {
	case APIKeyHeader:
		req.Header.Set("X-Api-Key", string(c.key))
	case JellyfinToken:
		req.Header.Set("Authorization", `MediaBrowser Token="`+string(c.key)+`"`)
	}
	req.Header.Set("Content-Type", contentType)
	return c.client.DoStatus(req, c.name, responseLimit)
}

func (c *Client) GetJSON(ctx context.Context, path string, query url.Values, result any) error {
	body, err := c.Get(ctx, path, query)
	if err != nil {
		return err
	}
	return DecodeJSON(body, result)
}

func DecodeJSON(body []byte, result any) error {
	if bytes.Equal(bytes.TrimSpace(body), []byte("null")) || json.Unmarshal(body, result) != nil {
		return fmt.Errorf("invalid JSON response")
	}
	return nil
}

// Page uses one-based page numbers for the *arr APIs.
func Page(page, pageSize int) (url.Values, error) {
	if page < 1 || pageSize < 1 || pageSize > 1000 {
		return nil, fmt.Errorf("page must be positive and page size must be between 1 and 1000")
	}
	return url.Values{"page": {strconv.Itoa(page)}, "pageSize": {strconv.Itoa(pageSize)}}, nil
}

// Offset uses zero-based indexes for APIs that support start/limit pagination.
func Offset(start, limit int, startKey, limitKey string) (url.Values, error) {
	if start < 0 || limit < 1 || limit > 1000 {
		return nil, fmt.Errorf("start must be nonnegative and limit must be between 1 and 1000")
	}
	return url.Values{startKey: {strconv.Itoa(start)}, limitKey: {strconv.Itoa(limit)}}, nil
}
