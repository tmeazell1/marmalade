package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/tmeazell1/marmalade/internal/tracing"
)

const maxBody = 1 << 20

type StatusError struct {
	Code int
}

func (e *StatusError) Error() string { return fmt.Sprintf("service returned HTTP %d", e.Code) }

// TimeoutError reports a request that ran out of time. Its message is the
// same generic text as other transport failures, so it cannot leak URLs.
type TimeoutError struct{}

func (*TimeoutError) Error() string { return "request failed or timed out" }

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}

type Client struct {
	HTTP   *http.Client
	Logger *slog.Logger
	// Observer receives bounded service names for attempts and request timeouts.
	Observer interface {
		ObserveAttempt(service, outcome string, attempt int)
		ObserveTimeout(service string)
	}
	Metrics interface {
		ObserveService(service, outcome string, duration time.Duration)
	}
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
	return c.DoLimit(req, service, maxBody)
}

// DoLimit behaves like Do, with an explicit maximum response size.
func (c *Client) DoLimit(req *http.Request, service string, limit int64) (result []byte, resultErr error) {
	service = safeService(service)
	ctx, span := tracing.Start(req.Context(), tracing.Service)
	tracing.Set(span, "service", service)
	defer func() {
		outcome := "success"
		var timeout *TimeoutError
		if errors.As(resultErr, &timeout) {
			outcome = "timeout"
			if c.Observer != nil {
				c.Observer.ObserveTimeout(service)
			}
		} else if resultErr != nil {
			outcome = "failed"
		}
		tracing.Finish(span, outcome)
		if err := tracing.Error(ctx); err != nil {
			result, resultErr = nil, err
		}
	}()
	if err := tracing.Error(ctx); err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	if limit <= 0 {
		return nil, fmt.Errorf("invalid response size limit")
	}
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
				if isTimeout(req.Context().Err()) {
					return nil, &TimeoutError{}
				}
				return nil, fmt.Errorf("request canceled or timed out")
			case <-timer.C:
			}
		}
		started := time.Now()
		resp, err := c.HTTP.Do(req)
		if err != nil {
			outcome := "failed"
			if isTimeout(err) || isTimeout(req.Context().Err()) {
				outcome = "timeout"
			}
			c.logAttempt(req.Context(), service, req.Method, outcome, 0, attempt+1, time.Since(started))
			if req.Context().Err() != nil || attempt == attempts-1 {
				if isTimeout(err) || isTimeout(req.Context().Err()) {
					return nil, &TimeoutError{}
				}
				return nil, fmt.Errorf("request failed or timed out")
			}
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		_ = resp.Body.Close()
		outcome := "success"
		switch {
		case resp.StatusCode < 200 || resp.StatusCode >= 300:
			outcome = "http_error"
		case readErr != nil && isTimeout(readErr):
			outcome = "timeout"
		case readErr != nil:
			outcome = "read_error"
		case int64(len(body)) > limit:
			outcome = "oversized"
		}
		if readErr != nil && outcome != "timeout" && (isTimeout(readErr) || isTimeout(req.Context().Err())) && c.Observer != nil {
			c.Observer.ObserveTimeout(service)
		}
		c.logAttempt(req.Context(), service, req.Method, outcome, resp.StatusCode, attempt+1, time.Since(started))
		if resp.StatusCode >= 500 && attempt < attempts-1 {
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, &StatusError{Code: resp.StatusCode}
		}
		if readErr != nil {
			if isTimeout(readErr) || isTimeout(req.Context().Err()) {
				return nil, &TimeoutError{}
			}
			return nil, fmt.Errorf("could not read service response")
		}
		if int64(len(body)) > limit {
			return nil, fmt.Errorf("service response exceeded size limit")
		}
		return body, nil
	}
	return nil, fmt.Errorf("request failed")
}

// DoStatus never follows redirects or retries and reports the exact HTTP status
// for outcomes that require conservative verification.
func (c *Client) DoStatus(req *http.Request, service string, limit int64) (status int, result []byte, resultErr error) {
	service = safeService(service)
	ctx, span := tracing.Start(req.Context(), tracing.Service)
	tracing.Set(span, "service", service)
	defer func() {
		outcome := "success"
		if resultErr != nil {
			outcome = "failed"
		}
		tracing.Finish(span, outcome)
		if err := tracing.Error(ctx); err != nil {
			status, result, resultErr = 0, nil, err
		}
	}()
	if err := tracing.Error(ctx); err != nil {
		return 0, nil, err
	}
	if limit <= 0 {
		return 0, nil, fmt.Errorf("invalid response size limit")
	}
	req = req.WithContext(ctx)
	started := time.Now()
	client := *c.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		outcome := "failed"
		if isTimeout(err) || isTimeout(req.Context().Err()) {
			outcome = "timeout"
		}
		c.logAttempt(req.Context(), service, req.Method, outcome, 0, 1, time.Since(started))
		if isTimeout(err) || isTimeout(req.Context().Err()) {
			return 0, nil, &TimeoutError{}
		}
		return 0, nil, fmt.Errorf("request failed or timed out")
	}
	status = resp.StatusCode
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	_ = resp.Body.Close()
	outcome := "success"
	if status < 200 || status >= 300 {
		outcome = "http_error"
	} else if readErr != nil && isTimeout(readErr) {
		outcome = "timeout"
	} else if readErr != nil {
		outcome = "read_error"
	} else if int64(len(body)) > limit {
		outcome = "oversized"
	}
	c.logAttempt(req.Context(), service, req.Method, outcome, status, 1, time.Since(started))
	if status < 200 || status >= 300 {
		return status, nil, &StatusError{Code: status}
	}
	if readErr != nil {
		if isTimeout(readErr) || isTimeout(req.Context().Err()) {
			return status, nil, &TimeoutError{}
		}
		return status, nil, fmt.Errorf("could not read service response")
	}
	if int64(len(body)) > limit {
		return status, nil, fmt.Errorf("service response exceeded size limit")
	}
	return status, body, nil
}

func (c *Client) logAttempt(ctx context.Context, service, method, outcome string, status, attempt int, elapsed time.Duration) {
	if c.Observer != nil {
		c.Observer.ObserveAttempt(service, outcome, attempt)
	}
	if c.Metrics != nil {
		c.Metrics.ObserveService(service, outcome, elapsed)
	}
	if c.Logger == nil {
		return
	}
	switch method {
	case http.MethodGet, http.MethodPost:
	default:
		method = "other"
	}
	level := slog.LevelInfo
	if outcome != "success" {
		level = slog.LevelWarn
	}
	c.Logger.Log(ctx, level, "service_request",
		"service", service, "method", method, "outcome", outcome,
		"http_status", status, "attempt", attempt, "duration_ms", elapsed.Milliseconds())
}

func safeService(service string) string {
	switch service {
	case "Sonarr", "Radarr", "Prowlarr", "Jellyfin", "SABnzbd", "qBittorrent", "Ultra", "ntfy":
		return service
	default:
		return "other"
	}
}

func NewRequest(ctx context.Context, method, rawURL string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, fmt.Errorf("could not create request")
	}
	return req, nil
}
