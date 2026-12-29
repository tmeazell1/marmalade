// Package approval defines the lifecycle of a proposed administrative action.
// It is not connected to the agent, user interface, or service clients.
package approval

import "errors"

type State string

const (
	Proposed    State = "proposed"
	Approved    State = "approved"
	Dispatching State = "dispatching"
	Accepted    State = "accepted"
	Verified    State = "verified"
	Rejected    State = "rejected"
	Cancelled   State = "cancelled"
	Expired     State = "expired"
	Failed      State = "failed"
	Unknown     State = "unknown"
)

var ErrInvalidTransition = errors.New("invalid approval state transition")

// ValidateTransition checks only the lifecycle edge. It does not authorize an
// action, verify evidence, persist a transition, or synchronize callers.
func ValidateTransition(from, to State) error {
	switch from {
	case Proposed:
		switch to {
		case Approved, Rejected, Cancelled, Expired:
			return nil
		}
	case Approved:
		switch to {
		case Dispatching, Cancelled, Expired:
			return nil
		}
	case Dispatching:
		switch to {
		case Accepted, Failed, Unknown:
			return nil
		}
	case Accepted, Unknown:
		if to == Verified {
			return nil
		}
	}
	return ErrInvalidTransition
}
