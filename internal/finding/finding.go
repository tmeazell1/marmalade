package finding

import (
	"strings"
	"time"
	"unicode"
)

type Severity string

const (
	Warning  Severity = "warning"
	Critical Severity = "critical"
)

type Finding struct {
	ID       string   `json:"id,omitempty"`
	Source   string   `json:"source"`
	Severity Severity `json:"severity"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	// Scope names the check that produced this finding, such as "failed:sabnzbd".
	// A finding can only be resolved when its scope was checked completely.
	Scope     string    `json:"scope"`
	DedupeKey string    `json:"dedupe_key"`
	FirstSeen time.Time `json:"first_seen,omitempty"`
	LastSeen  time.Time `json:"last_seen,omitempty"`
}

// Printable keeps untrusted service text on one line and removes terminal control characters.
func Printable(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
}

// Redact applies the redaction function to every human-readable field.
func Redact(findings []Finding, redact func(string) string) {
	for i := range findings {
		findings[i].Title = redact(findings[i].Title)
		findings[i].Detail = redact(findings[i].Detail)
		findings[i].DedupeKey = redact(findings[i].DedupeKey)
	}
}
