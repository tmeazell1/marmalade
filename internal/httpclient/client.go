package httpclient

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

const maxBody = 1 << 20

type Client struct {
	HTTP    *http.Client
	Logger  *slog.Logger
	Retries int
	Backoff time.Duration
}

func New(logger *slog.Logger) *Client {
	return &Client{
		HTTP: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		Logger: logger, Retries: 2, Backoff: 200 * time.Millisecond,
	}
}

// Do retries only GET requests, and never includes URLs or response bodies in errors or logs.
func (c *Client) Do(req *http.Request, service string) ([]byte, error) {
	attempts := 1
	if req.Method == http.MethodGet {
		attempts += c.Retries
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(c.Backoff * time.Duration(1<<(attempt-1)))
			select {
			case <-req.Context().Done():
				timer.Stop()
				return nil, fmt.Errorf("request canceled or timed out")
			case <-timer.C:
			}
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			if c.Logger != nil {
				c.Logger.Warn("service request failed", "service", service, "method", req.Method)
			}
			if req.Context().Err() != nil || attempt == attempts-1 {
				return nil, fmt.Errorf("request failed or timed out")
			}
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		_ = resp.Body.Close()
		if c.Logger != nil {
			c.Logger.Info("service response", "service", service, "method", req.Method, "status", resp.StatusCode)
		}
		if resp.StatusCode >= 500 && attempt < attempts-1 {
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("service returned HTTP %d", resp.StatusCode)
		}
		if readErr != nil {
			return nil, fmt.Errorf("could not read service response")
		}
		if len(body) > maxBody {
			return nil, fmt.Errorf("service response exceeded size limit")
		}
		return body, nil
	}
	return nil, fmt.Errorf("request failed")
}

func NewRequest(ctx context.Context, method, rawURL string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, fmt.Errorf("could not create request")
	}
	return req, nil
}
