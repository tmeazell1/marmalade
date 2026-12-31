// Package sonarrfixture starts an isolated, disposable Sonarr for opt-in tests.
package sonarrfixture

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	Image   = "lscr.io/linuxserver/sonarr@sha256:24acea2956a0ccb11f103877d9f4f8576600fb34bff34820ed749c2256dab89f"
	Version = "4.0.19.2979"
)

type Instance struct {
	Context context.Context
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

// Start never accepts an external service URL or a production configuration.
func Start(t *testing.T) *Instance {
	t.Helper()
	if os.Getenv("MARMALADE_SONARR_CONTRACT_TEST") != "1" {
		t.Skip("set MARMALADE_SONARR_CONTRACT_TEST=1 to run the disposable Sonarr contract test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	if err := exec.CommandContext(ctx, "docker", "image", "inspect", Image).Run(); err != nil {
		t.Fatal("the pinned disposable Sonarr image is not available locally")
	}
	rawID, err := exec.CommandContext(ctx, "docker", "run", "--pull=never", "--rm", "-d",
		"--tmpfs", "/config:rw,mode=0777", "--tmpfs", "/tv:rw,mode=0777",
		"-p", "127.0.0.1::8989", Image).Output()
	if err != nil {
		t.Fatal("could not start disposable Sonarr container")
	}
	id := strings.TrimSpace(string(rawID))
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) {
		t.Fatal("Docker returned an invalid container ID")
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if err := exec.CommandContext(cleanupCtx, "docker", "rm", "-f", id).Run(); err != nil {
			t.Errorf("could not remove disposable container %s", id)
		}
	})
	address, err := exec.CommandContext(ctx, "docker", "port", id, "8989/tcp").Output()
	if err != nil || !regexp.MustCompile(`^127\.0\.0\.1:[0-9]+$`).MatchString(strings.TrimSpace(string(address))) {
		t.Fatal("disposable Sonarr did not bind to loopback")
	}
	instance := &Instance{
		Context: ctx, BaseURL: "http://" + strings.TrimSpace(string(address)),
		HTTP: &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	ready := false
	for deadline := time.Now().Add(100 * time.Second); time.Now().Before(deadline); {
		raw, readErr := exec.CommandContext(ctx, "docker", "exec", id, "cat", "/config/config.xml").Output()
		if readErr == nil {
			var settings struct {
				APIKey string `xml:"ApiKey"`
			}
			if xml.Unmarshal(raw, &settings) == nil {
				instance.APIKey = settings.APIKey
			}
		}
		if instance.APIKey != "" {
			var status struct {
				AppName string `json:"appName"`
				Version string `json:"version"`
			}
			code, statusErr := instance.JSON(http.MethodGet, "/api/v3/system/status", nil, &status)
			if statusErr == nil && code == http.StatusOK {
				if status.AppName != "Sonarr" || status.Version != Version {
					t.Fatal("disposable Sonarr returned an unexpected identity or version")
				}
				ready = true
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("disposable Sonarr startup timed out")
		case <-time.After(2 * time.Second):
		}
	}
	if !ready {
		t.Fatal("disposable Sonarr did not become ready")
	}
	for _, path := range []string{"/api/v3/indexer", "/api/v3/downloadclient"} {
		var configured []json.RawMessage
		code, err := instance.JSON(http.MethodGet, path, nil, &configured)
		if err != nil || code != http.StatusOK || configured == nil || len(configured) != 0 {
			t.Fatal("disposable Sonarr has configured indexers or download clients, or they could not be checked")
		}
	}
	return instance
}

func (i *Instance) JSON(method, path string, input, output any) (int, error) {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return 0, fmt.Errorf("could not encode fixture request")
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(i.Context, method, i.BaseURL+path, body)
	if err != nil {
		return 0, fmt.Errorf("could not build fixture request")
	}
	req.Header.Set("X-Api-Key", i.APIKey)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := i.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("fixture request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && output != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(output); err != nil {
			return resp.StatusCode, fmt.Errorf("invalid fixture response")
		}
	}
	return resp.StatusCode, nil
}
