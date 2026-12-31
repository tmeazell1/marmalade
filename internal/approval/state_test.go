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
		Unknown:     {Verified, Failed},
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
		{Unknown, Accepted},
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

func TestSensitiveTransitionsRequireEvidence(t *testing.T) {
	cases := []struct {
		name     string
		from     State
		to       State
		evidence Evidence
		want     error
	}{
		{"approved without admin", Proposed, Approved, Evidence{}, ErrMissingAdminSession},
		{"approved stale preview", Proposed, Approved, Evidence{AdminSessionValid: true, ExactPreview: false, Unexpired: true}, ErrPreviewMismatch},
		{"approved expired", Proposed, Approved, Evidence{AdminSessionValid: true, ExactPreview: true, Unexpired: false}, ErrExpiredProposal},
		{"claim incomplete", Approved, Dispatching, Evidence{}, ErrPreviewMismatch},
		{"accepted unverified", Dispatching, Accepted, Evidence{}, ErrUnverifiedOutcome},
		{"failed without rejection proof", Dispatching, Failed, Evidence{}, ErrUnverifiedOutcome},
		{"unknown without ambiguity", Dispatching, Unknown, Evidence{}, ErrUnverifiedOutcome},
		{"unknown closed without review", Unknown, Failed, Evidence{DefiniteRejection: true}, ErrUnverifiedOutcome},
		{"verified without signal", Accepted, Verified, Evidence{}, ErrMissingVerification},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateEvidence(tc.from, tc.to, tc.evidence)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestSensitiveTransitionsAcceptCompleteEvidence(t *testing.T) {
	cases := []struct {
		from     State
		to       State
		evidence Evidence
	}{
		{Proposed, Approved, Evidence{AdminSessionValid: true, ExactPreview: true, Unexpired: true}},
		{Approved, Dispatching, Evidence{
			AdminSessionValid: true, ExactPreview: true, Unexpired: true,
			DispatchChecksComplete: true, LiveActionsEnabled: true,
			AllowlistVerified: true, ActorAuthorized: true,
			RateLimitAvailable: true, AuditAvailable: true,
		}},
		{Dispatching, Accepted, Evidence{VerifiedAcceptance: true}},
		{Dispatching, Failed, Evidence{DefiniteRejection: true}},
		{Dispatching, Unknown, Evidence{AmbiguousResponse: true}},
		{Accepted, Verified, Evidence{AuthoritativeVerified: true}},
	}
	for _, tc := range cases {
		if err := ValidateEvidence(tc.from, tc.to, tc.evidence); err != nil {
			t.Errorf("%s -> %s: %v", tc.from, tc.to, err)
		}
	}
}

func TestDispatchClaimRequiresEverySafetyPrecondition(t *testing.T) {
	complete := Evidence{
		AdminSessionValid: true, ExactPreview: true, Unexpired: true,
		DispatchChecksComplete: true, LiveActionsEnabled: true,
		AllowlistVerified: true, ActorAuthorized: true,
		RateLimitAvailable: true, AuditAvailable: true,
	}
	cases := []struct {
		name   string
		change func(*Evidence)
	}{
		{"live actions disabled", func(e *Evidence) { e.LiveActionsEnabled = false }},
		{"target not allowlisted", func(e *Evidence) { e.AllowlistVerified = false }},
		{"actor not authorized", func(e *Evidence) { e.ActorAuthorized = false }},
		{"rate limit unavailable", func(e *Evidence) { e.RateLimitAvailable = false }},
		{"audit unavailable", func(e *Evidence) { e.AuditAvailable = false }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			evidence := complete
			tc.change(&evidence)
			if err := ValidateEvidence(Approved, Dispatching, evidence); !errors.Is(err, ErrIncompleteChecks) {
				t.Fatalf("got %v, want %v", err, ErrIncompleteChecks)
			}
		})
	}
}
