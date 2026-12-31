package arr

// Shared by the add flows of Sonarr and, later, Radarr.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/tmeazell1/marmalade/internal/clients/api"
)

var (
	tagLabelPattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	errTag          = errors.New("could not resolve the tag")
)

func (c *Client) Volumes(ctx context.Context) ([]Volume, error) {
	var result []Volume
	err := c.api.GetJSON(ctx, "/api/v3/diskspace", nil, &result)
	return result, err
}

// EnsureTag returns the ID of the tag with this label, creating it if absent.
// Creating a tag is a service write; callers must authorize it first.
func (c *Client) EnsureTag(ctx context.Context, label string) (int, error) {
	if !tagLabelPattern.MatchString(label) {
		return 0, errTag
	}
	id, err := c.findTag(ctx, label)
	if err != nil || id != 0 {
		return id, err
	}
	body, err := json.Marshal(struct {
		Label string `json:"label"`
	}{label})
	if err != nil {
		return 0, errTag
	}
	status, response, err := c.api.PostJSONStatus(ctx, "/api/v3/tag", bytes.NewReader(body))
	var created Tag
	if err != nil || status != http.StatusCreated || api.DecodeJSON(response, &created) != nil ||
		created.ID <= 0 || !strings.EqualFold(created.Label, label) {
		return 0, errTag
	}
	verified, err := c.findTag(ctx, label)
	if err != nil || verified != created.ID {
		return 0, errTag
	}
	return verified, nil
}

// findTag returns zero when no tag has the label.
func (c *Client) findTag(ctx context.Context, label string) (int, error) {
	var tags []Tag
	if err := c.api.GetJSON(ctx, "/api/v3/tag", nil, &tags); err != nil {
		return 0, errTag
	}
	id := 0
	for _, tag := range tags {
		if strings.EqualFold(tag.Label, label) {
			if tag.ID <= 0 || id != 0 {
				return 0, errTag
			}
			id = tag.ID
		}
	}
	return id, nil
}
