package addgate

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const tagPrefix = "added-by-"

// Household is the configured list of people an addition can be attributed to.
// A selection is self-declared: it is not authentication or access control.
type Household struct {
	names []string
	slugs map[string]string
}

func NewHousehold(names []string) (Household, error) {
	household := Household{slugs: make(map[string]string, len(names))}
	if len(names) > 20 {
		return Household{}, errors.New("at most 20 household names are supported")
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		slug := slugify(name)
		if slug == "" || !utf8.ValidString(name) || name != strings.TrimSpace(name) ||
			utf8.RuneCountInString(name) > 40 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return Household{}, errors.New("each household name must be 1 to 40 characters and include a letter or digit (a-z, 0-9)")
		}
		if seen[slug] {
			return Household{}, errors.New("household names must be distinct after removing case and punctuation")
		}
		seen[slug] = true
		household.slugs[name] = slug
		household.names = append(household.names, name)
	}
	return household, nil
}

func (h Household) Configured() bool { return len(h.names) > 0 }

func (h Household) Names() []string { return append([]string(nil), h.names...) }

// TagLabel returns the service tag for an exactly matching configured name.
func (h Household) TagLabel(name string) (string, bool) {
	slug, ok := h.slugs[name]
	if !ok {
		return "", false
	}
	return tagPrefix + slug, true
}

func slugify(name string) string {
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
	return slug.String()
}
