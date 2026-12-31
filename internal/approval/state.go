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

var (
	ErrMissingAdminSession = errors.New("valid admin session required")
	ErrPreviewMismatch     = errors.New("proposal preview mismatch")
	ErrExpiredProposal     = errors.New("proposal expired")
	ErrIncompleteChecks    = errors.New("dispatch preconditions incomplete")
	ErrUnverifiedOutcome   = errors.New("response outcome not verified")
	ErrMissingVerification = errors.New("authoritative completion signal missing")
)

// Evidence contains only the deterministic facts needed to authorize a
// lifecycle decision. It never receives credentials or model output.
type Evidence struct {
	AdminSessionValid      bool
	ExactPreview           bool
	Unexpired              bool
	DispatchChecksComplete bool
	LiveActionsEnabled     bool
	AllowlistVerified      bool
	ActorAuthorized        bool
	RateLimitAvailable     bool
	AuditAvailable         bool
	VerifiedAcceptance     bool
	DefiniteRejection      bool
	AmbiguousResponse      bool
	AuthoritativeVerified  bool
	OwnerReviewed          bool
}

// ValidateEvidence applies evidence required by sensitive state transitions.
// The existing ValidateTransition deliberately remains evidence-free for
// lifecycle-only callers.
func ValidateEvidence(from, to State, evidence Evidence) error {
	if err := ValidateTransition(from, to); err != nil {
		return err
	}
	switch from {
	case Proposed:
		if to == Approved {
			if !evidence.AdminSessionValid {
				return ErrMissingAdminSession
			}
			if !evidence.ExactPreview {
				return ErrPreviewMismatch
			}
			if !evidence.Unexpired {
				return ErrExpiredProposal
			}
		}
	case Approved:
		if to == Dispatching {
			if !evidence.AdminSessionValid || !evidence.ExactPreview {
				return ErrPreviewMismatch
			}
			if !evidence.Unexpired {
				return ErrExpiredProposal
			}
			if !evidence.DispatchChecksComplete || !evidence.LiveActionsEnabled ||
				!evidence.AllowlistVerified || !evidence.ActorAuthorized ||
				!evidence.RateLimitAvailable || !evidence.AuditAvailable {
				return ErrIncompleteChecks
			}
		}
	case Dispatching:
		switch to {
		case Accepted:
			if !evidence.VerifiedAcceptance {
				return ErrUnverifiedOutcome
			}
		case Failed:
			if !evidence.DefiniteRejection {
				return ErrUnverifiedOutcome
			}
		case Unknown:
			if !evidence.AmbiguousResponse {
				return ErrUnverifiedOutcome
			}
		}
	case Accepted, Unknown:
		if to == Verified && !evidence.AuthoritativeVerified {
			return ErrMissingVerification
		}
		if to == Failed && !evidence.OwnerReviewed {
			return ErrUnverifiedOutcome
		}
	}
	return nil
}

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
	case Accepted:
		if to == Verified {
			return nil
		}
	case Unknown:
		// Failed is reachable only after the owner checks the service.
		if to == Verified || to == Failed {
			return nil
		}
	}
	return ErrInvalidTransition
}
