package approval

import (
	"errors"
	"testing"
)

func TestValidTransitions(t *testing.T) {
	cases := map[State][]State{
		Proposed:    {Approved, Rejected, Cancelled, Expired},
		Approved:    {Dispatching, Cancelled, Expired},
		Dispatching: {Accepted, Failed, Unknown},
		Accepted:    {Verified},
		Unknown:     {Verified},
	}
	for from, targets := range cases {
		for _, to := range targets {
			if err := ValidateTransition(from, to); err != nil {
				t.Errorf("%s -> %s: %v", from, to, err)
			}
		}
	}
}

func TestTransitionsRejectBypassesAndRetries(t *testing.T) {
	cases := []struct {
		from State
		to   State
	}{
		{Proposed, Dispatching},
		{Proposed, Verified},
		{Approved, Accepted},
		{Approved, Verified},
		{Dispatching, Cancelled},
		{Dispatching, Verified},
		{Accepted, Dispatching},
		{Unknown, Dispatching},
		{Unknown, Failed},
		{Rejected, Approved},
		{Cancelled, Approved},
		{Expired, Approved},
		{Failed, Dispatching},
		{Verified, Dispatching},
		{"", Proposed},
		{Proposed, ""},
		{"invalid", Approved},
		{Approved, "invalid"},
	}
	for _, tc := range cases {
		if err := ValidateTransition(tc.from, tc.to); !errors.Is(err, ErrInvalidTransition) {
			t.Errorf("%q -> %q: expected invalid transition, got %v", tc.from, tc.to, err)
		}
	}
}
