// Package notify delivers finding events to the console and ntfy.
package notify

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/tmeazell1/marmalade/internal/finding"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
)

type Notifier interface {
	Notify(context.Context, []store.Event) error
}

// Console writes full finding details to a local writer.
type Console struct{ Out io.Writer }

func (c Console) Notify(_ context.Context, events []store.Event) error {
	for _, e := range events {
		f := e.Finding
		if _, err := fmt.Fprintf(c.Out, "[%s] %s %s: %s - %s\n", strings.ToUpper(string(e.Kind)), f.Severity, f.Source,
			finding.Printable(f.Title), finding.Printable(f.Detail)); err != nil {
			return fmt.Errorf("could not write notification: %w", err)
		}
	}
	return nil
}

var topicPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Ntfy posts generic status summaries without titles, paths, or details.
type Ntfy struct {
	url    string
	client *httpclient.Client
}

// NewNtfy accepts a topic name on ntfy.sh or a full HTTPS topic URL for a self-hosted server.
func NewNtfy(topic string, client *httpclient.Client) (*Ntfy, error) {
	target := ""
	if topicPattern.MatchString(topic) {
		target = "https://ntfy.sh/" + topic
	} else if u, err := url.Parse(topic); err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && topicPattern.MatchString(strings.TrimPrefix(u.Path, "/")) {
		target = topic
	} else {
		return nil, fmt.Errorf("NTFY_TOPIC must be a topic name or an HTTPS topic URL")
	}
	if client == nil {
		return nil, fmt.Errorf("HTTP client is required")
	}
	return &Ntfy{url: target, client: client}, nil
}

var categories = map[string]string{
	"reachability": "service unreachable",
	"health":       "health warning",
	"queue":        "import problem",
	"stalled":      "stalled download",
	"failed":       "failed download",
	"indexers":     "indexer disabled",
	"disk":         "low disk space",
}

// Summary describes events by count, severity, service, and check type only.
func Summary(events []store.Event) (string, error) {
	counts := map[string]int{}
	for _, e := range events {
		switch e.Kind {
		case store.New, store.Reminder, store.Resolved:
		default:
			return "", fmt.Errorf("notification contains an invalid event kind")
		}
		switch e.Finding.Severity {
		case finding.Warning, finding.Critical:
		default:
			return "", fmt.Errorf("notification contains an invalid severity")
		}
		source := strings.ToLower(e.Finding.Source)
		switch source {
		case "sonarr", "radarr", "prowlarr", "jellyfin", "sabnzbd", "qbittorrent":
		default:
			return "", fmt.Errorf("notification contains an invalid service")
		}
		check, _, _ := strings.Cut(e.Finding.Scope, ":")
		category := categories[check]
		if category == "" {
			category = "finding"
		}
		counts[fmt.Sprintf("%s: %s %s (%s)", e.Kind, e.Finding.Severity, category, source)]++
	}
	lines := make([]string, 0, len(counts))
	for line, n := range counts {
		if n > 1 {
			line += fmt.Sprintf(" x%d", n)
		}
		lines = append(lines, line)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n"), nil
}

func (n *Ntfy) Notify(ctx context.Context, events []store.Event) error {
	if len(events) == 0 {
		return nil
	}
	message, err := Summary(events)
	if err != nil {
		return err
	}
	priority := "default"
	for _, e := range events {
		if e.Kind != store.Resolved && e.Finding.Severity == finding.Critical {
			priority = "high"
		}
	}
	return n.Send(ctx, message, priority)
}

// Send posts a message; POST requests are never retried by the HTTP client.
func (n *Ntfy) Send(ctx context.Context, message, priority string) error {
	req, err := httpclient.NewRequest(ctx, http.MethodPost, n.url, strings.NewReader(message))
	if err != nil {
		return fmt.Errorf("could not create ntfy request")
	}
	req.Header.Set("Title", "Marmalade")
	req.Header.Set("Priority", priority)
	if _, err := n.client.Do(req, "ntfy"); err != nil {
		return fmt.Errorf("ntfy delivery failed: %w", err)
	}
	return nil
}
