package addgate

import (
	"errors"

	householdidentity "github.com/tmeazell1/marmalade/internal/household"
)

// Household is the configured list of people an addition can be attributed to.
// A selection is self-declared: it is not authentication or access control.
type Household struct {
	names  []string
	labels map[string]string
}

func NewHousehold(names []string) (Household, error) {
	household := Household{labels: make(map[string]string, len(names))}
	if len(names) > 20 {
		return Household{}, errors.New("at most 20 household names are supported")
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		label, err := householdidentity.RequesterLabel(name)
		if err != nil {
			return Household{}, err
		}
		if seen[label] {
			return Household{}, errors.New("household names must be distinct after removing case and punctuation")
		}
		seen[label] = true
		household.labels[name] = label
		household.names = append(household.names, name)
	}
	return household, nil
}

func (h Household) Configured() bool { return len(h.names) > 0 }

func (h Household) Names() []string { return append([]string(nil), h.names...) }

// TagLabel returns the service tag for an exactly matching configured name.
func (h Household) TagLabel(name string) (string, bool) {
	label, ok := h.labels[name]
	if !ok {
		return "", false
	}
	return label, true
}
