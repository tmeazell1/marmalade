// Package household contains media-service-independent requester identity rules.
package household

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RequesterLabel derives the service label used for a household member.
func RequesterLabel(name string) (string, error) {
	var slug strings.Builder
	separate := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if separate && slug.Len() > 0 {
				slug.WriteByte('-')
			}
			slug.WriteRune(r)
			separate = false
		} else {
			separate = true
		}
	}
	if slug.Len() == 0 || !utf8.ValidString(name) || name != strings.TrimSpace(name) ||
		utf8.RuneCountInString(name) > 40 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", errors.New("each household name must be 1 to 40 characters and include a letter or digit (a-z, 0-9)")
	}
	return "added-by-" + slug.String(), nil
}

// UniqueRequesterLabel refuses labels that another eligible account would share.
func UniqueRequesterLabel(name string, names []string) (string, error) {
	label, err := RequesterLabel(name)
	if err != nil {
		return "", err
	}
	found := false
	for _, other := range names {
		if other == name {
			found = true
			continue
		}
		otherLabel, err := RequesterLabel(other)
		if err == nil && otherLabel == label {
			return "", errors.New("household requester labels are ambiguous")
		}
	}
	if !found {
		return "", errors.New("household requester is unavailable")
	}
	return label, nil
}
