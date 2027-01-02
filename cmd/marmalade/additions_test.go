package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/approval"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
)

func TestAdditionsDisableStopsPendingActionsWithoutServiceConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	state, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	ctx := context.Background()
	endpoint := strings.Repeat("a", 64)
	if err := state.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	proposal := store.ApprovalProposal{ID: "pending", Action: store.SonarrSeriesAddLiveAction,
		TargetRef: "sonarr:tvdb:123", PreviewJSON: `{}`, CreatorSessionRef: "owner",
		State: approval.Proposed, CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	if err := state.CreateLiveSeriesProposalChecked(ctx, proposal, func() (time.Time, bool) { return now, true }); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_MONTHLY_BUDGET_USD", "invalid")
	var out, errOut strings.Builder
	if code := runIO(ctx, []string{"additions", "--disable", "--state-db", path}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("disable failed: %d %s", code, errOut.String())
	}
	saved, err := state.GetProposal(ctx, proposal.ID)
	if err != nil || saved.State != approval.Expired || !strings.Contains(out.String(), "paused") {
		t.Fatalf("pending proposal survived kill switch: %+v %v", saved, err)
	}
	// A restart re-enables the default, which must not undo the owner's pause.
	if err := state.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	if enabled, err := state.DefaultSeriesAddsEnabled(ctx, endpoint); err != nil || enabled {
		t.Fatalf("restart undid the pause: %v %v", enabled, err)
	}
	if code := runIO(ctx, []string{"additions", "--enable", "--state-db", path}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("enable failed: %d %s", code, errOut.String())
	}
	if err := state.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	if enabled, err := state.DefaultSeriesAddsEnabled(ctx, endpoint); err != nil || !enabled {
		t.Fatalf("resume after restart failed: %v %v", enabled, err)
	}
	for _, flags := range [][]string{{"--disable", "--confirm"}, {"--enable", "--disable"}} {
		args := append([]string{"additions", "--state-db", path}, flags...)
		if code := runIO(ctx, args, strings.NewReader(""), &out, &errOut); code != 2 {
			t.Fatalf("conflicting flags %v accepted: %d", flags, code)
		}
	}
}

func TestAdditionsCommandWithNothingStuck(t *testing.T) {
	var out, errOut strings.Builder
	code := runAdditions(context.Background(), config.Config{}, httpclient.New(nil),
		options{statePath: filepath.Join(t.TempDir(), "state.sqlite")}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "No series additions need review") {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
}

// seedStuckAddition leaves a claimed attempt behind, as a crash mid-add would.
func seedStuckAddition(t *testing.T, path, endpoint string) {
	t.Helper()
	ctx := context.Background()
	state, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	now := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	clock := func() (time.Time, bool) { return now, true }
	if err := state.EnableDefaultSeriesAdds(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	proposal := store.ApprovalProposal{ID: "stuck", Action: store.SonarrSeriesAddLiveAction, TargetRef: "sonarr:tvdb:123",
		PreviewJSON: `{"title":"Synthetic Show"}`, CreatorSessionRef: "owner", State: approval.Proposed,
		CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	if err := state.CreateLiveSeriesProposalChecked(ctx, proposal, clock); err != nil {
		t.Fatal(err)
	}
	evidence := approval.Evidence{AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
		LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true,
		RateLimitAvailable: true, AuditAvailable: true}
	if err := state.TransitionProposal(ctx, "stuck", "", approval.Approved, "owner", "approved", evidence, now); err != nil {
		t.Fatal(err)
	}
	if err := state.ClaimDefaultSeriesAdd(ctx, "stuck", "stuck-attempt", "owner", endpoint, evidence, clock, 0, ""); err != nil {
		t.Fatal(err)
	}
}

func TestAdditionsCommandReviewsOnlyWithConfirm(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("review sent a write")
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer server.Close()
	cfg := config.Config{Sonarr: config.Service{URL: server.URL, APIKey: "fake-key"}}
	client, err := sonarr.New(cfg.Sonarr, httpclient.New(nil))
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := client.LiveSeriesEndpointReference()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.sqlite")
	seedStuckAddition(t, path, endpoint)
	run := func(cfg config.Config, confirm bool) (int, string) {
		var out, errOut strings.Builder
		code := runAdditions(context.Background(), cfg, httpclient.New(nil), options{statePath: path, confirm: confirm}, &out, &errOut)
		return code, out.String() + errOut.String()
	}
	other := config.Config{Sonarr: config.Service{URL: server.URL + "/other", APIKey: "fake-key"}}
	if code, text := run(other, true); code != 1 || !strings.Contains(text, "does not match") {
		t.Fatalf("different Sonarr accepted: %d %q", code, text)
	}
	if code, text := run(cfg, false); code != 0 || !strings.Contains(text, `"Synthetic Show"`) || !strings.Contains(text, "NOT in Sonarr") {
		t.Fatalf("preview: %d %q", code, text)
	}
	if code, text := run(cfg, true); code != 0 || !strings.Contains(text, "no longer blocked") {
		t.Fatalf("confirm: %d %q", code, text)
	}
	state, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	if stuck, err := state.StuckSeriesAdds(context.Background()); err != nil || len(stuck) != 0 {
		t.Fatalf("still stuck: %v %v", stuck, err)
	}
}
