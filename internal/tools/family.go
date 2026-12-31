package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/tmeazell1/marmalade/internal/obs"
)

type familyUserKey struct{}

// WithFamilyUser binds a server-authenticated identity to a family request.
func WithFamilyUser(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, familyUserKey{}, userID)
}

func familyUser(ctx context.Context) string {
	userID, _ := ctx.Value(familyUserKey{}).(string)
	return userID
}

// NewFamilyCatalog creates a family-only registry from explicitly reviewed
// per-user title lists. The catalog is not a live availability source.
func NewFamilyCatalog(catalogs map[string][]string, redact func(string) string) (*Registry, error) {
	if len(catalogs) == 0 || len(catalogs) > 256 || redact == nil {
		return nil, fmt.Errorf("invalid family catalog configuration")
	}
	entries := make(map[string]map[string]bool, len(catalogs))
	for userID, titles := range catalogs {
		if userID == "" || len(userID) > 128 || strings.TrimSpace(userID) != userID ||
			strings.ContainsAny(userID, "\r\n") || len(titles) > 10000 {
			return nil, fmt.Errorf("invalid family catalog configuration")
		}
		userTitles := make(map[string]bool, len(titles))
		for _, title := range titles {
			normalized, ok := familyTitle(title)
			if !ok || userTitles[normalized] {
				return nil, fmt.Errorf("invalid family catalog configuration")
			}
			userTitles[normalized] = true
		}
		entries[userID] = userTitles
	}
	r := &Registry{redact: redact, entries: map[string]registered{}, ceiling: TierRead, familyOnly: true, familyUsers: make(map[string]bool, len(entries))}
	for userID := range entries {
		r.familyUsers[userID] = true
	}
	err := r.add(TierRead, map[string]entry{
		"check_family_title": {
			definition: Definition{
				Name:        "check_family_title",
				Description: "Check whether an exact title is in this user's manually curated catalog. This does not establish current availability.",
				Parameters:  json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","minLength":1,"maxLength":128}},"required":["title"],"additionalProperties":false}`),
			},
			run: func(ctx context.Context, raw json.RawMessage) (any, error) {
				userID, ok := ctx.Value(familyUserKey{}).(string)
				if !ok || userID == "" {
					return nil, fmt.Errorf("tool access denied")
				}
				userTitles, ok := entries[userID]
				if !ok {
					return nil, fmt.Errorf("tool access denied")
				}
				args, err := decode[struct {
					Title string `json:"title"`
				}](raw)
				title, valid := familyTitle(args.Title)
				if err != nil || !valid {
					return nil, fmt.Errorf("invalid tool arguments")
				}
				listed := userTitles[title]
				return observedStatus("family_catalog", struct {
					Listed           bool   `json:"listed"`
					LiveAvailability string `json:"live_availability"`
				}{listed, "unknown"}, obs.Partial), nil
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("family tool registration: %w", err)
	}
	return r, nil
}

func familyTitle(title string) (string, bool) {
	title = strings.TrimSpace(title)
	if title == "" || len(title) > 512 || !utf8.ValidString(title) || utf8.RuneCountInString(title) > 128 {
		return "", false
	}
	return strings.ToLower(title), true
}
