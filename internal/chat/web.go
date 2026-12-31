package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/tmeazell1/marmalade/internal/addgate"
	"github.com/tmeazell1/marmalade/internal/approval"
	"github.com/tmeazell1/marmalade/internal/clients/jellyfin"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/httpclient"
	"github.com/tmeazell1/marmalade/internal/store"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type Web struct {
	session           Session
	host              string
	token             string
	page              *template.Template
	auth              *auth
	approvals         *store.Store
	jellyfin          *jellyfin.Client
	sonarr            *sonarr.Client
	seriesKey         string
	redact            func(string) string
	family            *FamilyWeb
	liveItemID        string
	liveSeriesTVDBID  int
	seriesEndpointRef string
	defaultSeriesAdds bool
	minFreePercent    float64
	household         addgate.Household
	quota             addgate.QuotaReader
}

// NewHouseholdSeriesEngine creates the shared series engine without an admin web login.
func NewHouseholdSeriesEngine(state *store.Store, client *sonarr.Client, redact func(string) string, allowAdd bool) (*Web, error) {
	if state == nil {
		return nil, fmt.Errorf("household series state is required")
	}
	engine := &Web{approvals: state}
	if allowAdd {
		return NewWebWithDefaultSeriesAdds(engine, client, redact)
	}
	return NewWebWithSeriesAddPreview(engine, client, redact)
}

// WithStorageQuota gates additions on the account quota instead of the disks
// Sonarr reports.
func (w *Web) WithStorageQuota(quota addgate.QuotaReader) *Web {
	configured := *w
	configured.quota = quota
	return &configured
}

// WithSeriesAddPolicy applies the configured storage floor and household roster.
// A zero percentage keeps the default.
func (w *Web) WithSeriesAddPolicy(minFreePercent float64, household addgate.Household) *Web {
	configured := *w
	if minFreePercent != 0 {
		configured.minFreePercent = minFreePercent
	}
	configured.household = household
	return &configured
}

// NewWebWithSeriesAddPreview attaches read-only series preparation before serving.
func NewWebWithSeriesAddPreview(web *Web, client *sonarr.Client, redact func(string) string) (*Web, error) {
	if web == nil || client == nil || redact == nil {
		return nil, fmt.Errorf("series preview dependencies are required")
	}
	key, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("could not initialize series preview protection")
	}
	configured := *web
	configured.sonarr = client
	configured.seriesKey = key
	configured.redact = redact
	configured.liveSeriesTVDBID = 0
	configured.seriesEndpointRef = ""
	configured.defaultSeriesAdds = false
	configured.minFreePercent = addgate.DefaultMinFreePercent
	return &configured, nil
}

// NewWebWithDefaultSeriesAdds permits confirmed additions without a startup target.
func NewWebWithDefaultSeriesAdds(web *Web, client *sonarr.Client, redact func(string) string) (*Web, error) {
	if client == nil {
		return nil, fmt.Errorf("Sonarr client is required")
	}
	ref, err := client.LiveSeriesEndpointReference()
	if err != nil {
		return nil, err
	}
	configured, err := NewWebWithSeriesAddPreview(web, client, redact)
	if err != nil {
		return nil, err
	}
	configured.seriesEndpointRef = ref
	configured.defaultSeriesAdds = true
	return configured, nil
}

// NewWebWithLiveSeriesTarget exposes only the explicitly authorized live target.
func NewWebWithLiveSeriesTarget(web *Web, client *sonarr.Client, redact func(string) string, tvdbID int) (*Web, error) {
	if tvdbID <= 0 || int64(tvdbID) > 2147483647 || client == nil {
		return nil, fmt.Errorf("invalid live series target")
	}
	ref, err := client.LiveSeriesEndpointReference()
	if err != nil {
		return nil, err
	}
	configured, err := NewWebWithSeriesAddPreview(web, client, redact)
	if err != nil {
		return nil, err
	}
	configured.liveSeriesTVDBID = tvdbID
	configured.seriesEndpointRef = ref
	return configured, nil
}

var (
	errPreviewServer = errors.New("could not read Jellyfin server")
	errPreviewItem   = errors.New("could not read exact Jellyfin item")
)

// NewWeb only accepts a loopback listener address, with the exact host checked on requests.
// Chat requires signing in with password.
func NewWeb(session Session, addr net.Addr, password string) (*Web, error) {
	return NewWebWithApprovals(session, addr, password, nil, nil)
}

// NewWebWithApprovals attaches the Phase 3 isolated approval store and read-only
// Jellyfin client. Both remain optional for existing chat deployments.
func NewWebWithApprovals(session Session, addr net.Addr, password string, approvals *store.Store, jellyfinClient *jellyfin.Client) (*Web, error) {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil || host != "127.0.0.1" || port == "" || session == nil {
		return nil, fmt.Errorf("web chat requires an IPv4 loopback listener and session")
	}
	if len(password) < MinPasswordLength {
		return nil, fmt.Errorf("web chat password must be at least %d characters", MinPasswordLength)
	}
	token, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("could not initialize web protection")
	}
	page, err := template.New("pages").Parse(webPage + loginPage + pageStyle)
	if err != nil {
		return nil, fmt.Errorf("could not initialize web page: %w", err)
	}
	return &Web{
		session: session, host: addr.String(), token: token, page: page,
		auth: newAuth(password), approvals: approvals, jellyfin: jellyfinClient,
	}, nil
}

// NewWebWithFamily attaches a separately authenticated, loopback-only family
// handler. Admin sessions, cookies, routes, and approvals remain independent.
func NewWebWithFamily(session Session, addr net.Addr, password string, approvals *store.Store, jellyfinClient *jellyfin.Client, family *FamilyWeb) (*Web, error) {
	web, err := NewWebWithApprovals(session, addr, password, approvals, jellyfinClient)
	if err != nil {
		return nil, err
	}
	if family == nil || family.auth == nil || family.host != addr.String() {
		return nil, fmt.Errorf("family web chat is required")
	}
	if family.auth.accounts != nil {
		return nil, fmt.Errorf("stored family accounts cannot be attached to the admin web chat")
	}
	for _, familyPassword := range family.auth.passwords {
		if len(password) <= 72 && bcrypt.CompareHashAndPassword(familyPassword, []byte(password)) == nil {
			return nil, fmt.Errorf("family and admin passwords must be distinct")
		}
	}
	web.family = family
	return web, nil
}

// NewWebWithLiveTarget adds an exact one-item live-dispatch authorization.
// It does not enable the store kill switch or bypass preview/approval checks.
func NewWebWithLiveTarget(session Session, addr net.Addr, password string, approvals *store.Store, jellyfinClient *jellyfin.Client, liveItemID string) (*Web, error) {
	liveItemID, err := approval.CanonicalJellyfinID(liveItemID)
	if err != nil {
		return nil, fmt.Errorf("invalid live target")
	}
	web, err := NewWebWithApprovals(session, addr, password, approvals, jellyfinClient)
	if err != nil {
		return nil, err
	}
	web.liveItemID = liveItemID
	return web, nil
}

func (w *Web) matchesLiveTarget(itemID string) bool {
	canonical, err := approval.CanonicalJellyfinID(itemID)
	return err == nil && w.liveItemID != "" && canonical == w.liveItemID
}

func (w *Web) ServeHTTP(out http.ResponseWriter, req *http.Request) {
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || req.Host != w.host {
		http.Error(out, "Forbidden", http.StatusForbidden)
		return
	}
	if w.family != nil && (req.URL.Path == "/family" || strings.HasPrefix(req.URL.Path, "/family/")) {
		w.family.ServeHTTP(out, req)
		return
	}
	out.Header().Set("Cache-Control", "no-store")
	out.Header().Set("X-Content-Type-Options", "nosniff")
	out.Header().Set("Referrer-Policy", "no-referrer")
	out.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+w.token+"'; style-src 'nonce-"+w.token+"'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	if req.Method == http.MethodGet && req.URL.Path == "/" {
		name := "login"
		if w.auth.valid(req) {
			name = "chat"
		}
		var page bytes.Buffer
		if err := w.page.ExecuteTemplate(&page, name, w.token); err != nil {
			http.Error(out, "Could not render chat", http.StatusInternalServerError)
			return
		}
		out.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := out.Write(page.Bytes()); err != nil {
			log.Print("failed to write chat page")
		}
		return
	}
	if req.Method != http.MethodPost || req.Header.Get("Origin") != "http://"+w.host || req.Header.Get("X-Marmalade-Token") != w.token || req.Header.Get("Content-Type") != "application/json" {
		http.Error(out, "Forbidden", http.StatusForbidden)
		return
	}
	if req.URL.Path == "/api/login" {
		w.handleLogin(out, req)
		return
	}
	if !w.auth.valid(req) {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	switch req.URL.Path {
	case "/api/chat":
		w.handleChat(out, req)
	case "/api/reset":
		if err := w.session.Reset(req.Context()); err != nil {
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "could not clear conversation"})
			return
		}
		writeJSON(out, http.StatusOK, map[string]string{"status": "cleared"})
	case "/api/logout":
		w.auth.logout(req)
		http.SetCookie(out, newCookie("", -1))
		writeJSON(out, http.StatusOK, map[string]string{"status": "signed out"})
	case "/api/series-add/options", "/api/series-add/preview", "/api/series-add/propose", "/api/series-add/confirm", "/api/series-add/cancel",
		"/api/series-add/live-propose", "/api/series-add/live-approve", "/api/series-add/live-cancel", "/api/series-add/live-dispatch", "/api/series-add/live-confirm-add":
		w.handleSeriesAddPreview(out, req)
	default:
		if strings.HasPrefix(req.URL.Path, "/api/approval/") {
			w.handleApproval(out, req)
			return
		}
		http.NotFound(out, req)
	}
}

// decodeBody reads a single bounded JSON object with no unknown fields.
func decodeBody(out http.ResponseWriter, req *http.Request, value any) bool {
	d := json.NewDecoder(http.MaxBytesReader(out, req.Body, 8192))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil || d.Decode(&struct{}{}) != io.EOF {
		writeJSON(out, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return false
	}
	return true
}

func (w *Web) handleLogin(out http.ResponseWriter, req *http.Request) {
	var input struct {
		Password string `json:"password"`
	}
	if !decodeBody(out, req, &input) {
		return
	}
	status, token := w.auth.login(input.Password)
	switch status {
	case http.StatusOK:
		http.SetCookie(out, newCookie(token, int(sessionLifetime.Seconds())))
		writeJSON(out, status, map[string]string{"status": "signed in"})
	case http.StatusTooManyRequests:
		writeJSON(out, status, map[string]string{"error": "too many attempts; wait a minute"})
	case http.StatusUnauthorized:
		writeJSON(out, status, map[string]string{"error": "incorrect password"})
	default:
		writeJSON(out, status, map[string]string{"error": "could not sign in"})
	}
}

func (w *Web) handleChat(out http.ResponseWriter, req *http.Request) {
	var input struct {
		Message string `json:"message"`
	}
	if !decodeBody(out, req, &input) {
		return
	}
	if strings.TrimSpace(input.Message) == "" || len(input.Message) > 4096 {
		writeJSON(out, http.StatusBadRequest, map[string]string{"error": "message must be between 1 and 4096 bytes"})
		return
	}
	ctx := req.Context()
	var pending *seriesProposalResult
	alreadyManaged := false
	blockedReason := ""
	if w.defaultSeriesAdds && w.approvals != nil && w.sonarr != nil && w.redact != nil && w.seriesKey != "" {
		ctx = tools.WithSeriesAddRequest(ctx, func(ctx context.Context, tvdbID int) (tools.SeriesAddCandidate, error) {
			if pending != nil {
				return tools.SeriesAddCandidate{}, errors.New("only one series can be confirmed per message")
			}
			settings, err := w.defaultSeriesAddInput(ctx, tvdbID)
			if err != nil {
				return tools.SeriesAddCandidate{}, err
			}
			proposal, _, err := w.createSeriesProposal(req.WithContext(ctx), settings, true)
			if err != nil {
				alreadyManaged = errors.Is(err, errSeriesAlreadyManaged)
				var blocked *addgate.Blocked
				if errors.As(err, &blocked) {
					blockedReason = blocked.Reason
				}
				return tools.SeriesAddCandidate{}, err
			}
			pending = &proposal
			return tools.SeriesAddCandidate{Title: proposal.Preview.Title, Year: proposal.Preview.Year}, nil
		})
	}
	answer, traces, err := w.session.AskWithTrace(ctx, tools.Admin, input.Message)
	if err != nil {
		if alreadyManaged {
			w.seriesAddReply(out, req, http.StatusOK, map[string]any{"answer": "This series is already in Sonarr.", "tools": traces})
			return
		}
		if blockedReason != "" {
			w.seriesAddReply(out, req, http.StatusOK, map[string]any{"answer": blockedReason, "tools": traces})
			return
		}
		w.seriesAddReply(out, req, http.StatusBadGateway, map[string]any{"error": err.Error(), "tools": traces, "answer": answer})
		return
	}
	response := map[string]any{"answer": answer, "tools": traces}
	if pending != nil {
		response["answer"] = "I found a match. Please confirm below."
		confirmation := map[string]any{
			"proposal_id": pending.ProposalID, "title": pending.Preview.Title, "year": pending.Preview.Year,
		}
		if w.household.Configured() {
			confirmation["requesters"] = w.household.Names()
		}
		response["confirmation"] = confirmation
	} else if blockedReason != "" {
		response["answer"] = blockedReason
	}
	err = w.auth.withValid(req, func(check func() (time.Time, bool)) error {
		if _, valid := check(); !valid {
			return errSessionInvalid
		}
		writeJSON(out, http.StatusOK, response)
		return nil
	})
	if errors.Is(err, errSessionInvalid) {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
	}
}

func (w *Web) exactEpisodePreview(ctx context.Context, itemID string) (approval.EpisodeRefreshPreview, string, string, error) {
	if w.jellyfin == nil {
		return approval.EpisodeRefreshPreview{}, "", "", errors.New("jellyfin approval client not configured")
	}
	server, err := w.jellyfin.SystemInfo(ctx)
	if err != nil {
		return approval.EpisodeRefreshPreview{}, "", "", errPreviewServer
	}
	item, err := w.jellyfin.Item(ctx, itemID)
	if err != nil {
		return approval.EpisodeRefreshPreview{}, "", "", errPreviewItem
	}
	season := 0
	presentSeason := item.SeasonNumber != nil
	if presentSeason {
		season = *item.SeasonNumber
	}
	episode := 0
	presentEpisode := item.EpisodeNumber != nil
	if presentEpisode {
		episode = *item.EpisodeNumber
	}
	preview, targetRef, err := approval.BuildEpisodeRefreshPreview(
		approval.ServerIdentity{ID: server.ID, Name: server.ServerName, Version: server.Version},
		approval.EpisodeIdentity{
			ID: item.ID, Name: item.Name, Type: item.Type, SeriesID: item.SeriesID,
			SeasonNumber: season, EpisodeNumber: episode,
			PresentSeason: presentSeason, PresentEpisode: presentEpisode,
		})
	if err != nil {
		return approval.EpisodeRefreshPreview{}, "", "", err
	}
	raw, err := json.Marshal(preview)
	if err != nil {
		return approval.EpisodeRefreshPreview{}, "", "", errors.New("could not encode preview")
	}
	return preview, targetRef, string(raw), nil
}

func (w *Web) handleApproval(out http.ResponseWriter, req *http.Request) {
	if w.approvals == nil {
		writeJSON(out, http.StatusServiceUnavailable, map[string]string{"error": "approval storage unavailable"})
		return
	}
	sessionRef := w.auth.sessionRef(req)
	if sessionRef == "" {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	switch req.URL.Path {
	case "/api/approval/propose":
		var input struct {
			ItemID string `json:"item_id"`
		}
		if !decodeBody(out, req, &input) {
			return
		}
		if w.liveItemID != "" && !w.matchesLiveTarget(input.ItemID) {
			writeJSON(out, http.StatusForbidden, map[string]string{"error": "live dispatch is authorized only for the exact target"})
			return
		}
		preview, targetRef, previewJSON, err := w.exactEpisodePreview(req.Context(), input.ItemID)
		if err != nil {
			message := "could not build exact preview"
			switch {
			case errors.Is(err, errPreviewServer):
				message = "could not read Jellyfin server"
			case errors.Is(err, errPreviewItem):
				message = "could not read a unique exact Jellyfin item"
			case errors.Is(err, approval.ErrUnsupportedVersion):
				message = "Jellyfin version is unsupported; preview supports versions " + approval.SupportedJellyfinVersion + " and " + approval.PreviewJellyfinVersion
			case errors.Is(err, approval.ErrInvalidServerIdentity):
				message = "Jellyfin server identity is missing or invalid"
			case errors.Is(err, approval.ErrInvalidEpisode):
				message = "item is not a valid episode with the required details"
			}
			writeJSON(out, http.StatusUnprocessableEntity, map[string]string{"error": message})
			return
		}
		id, err := randomToken()
		if err != nil {
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "could not create proposal"})
			return
		}
		var proposal store.ApprovalProposal
		err = w.auth.withValid(req, func(check func() (time.Time, bool)) error {
			created, valid := check()
			if !valid {
				return errSessionInvalid
			}
			proposal = store.ApprovalProposal{
				ID: id, Action: store.EpisodeMetadataRefreshAction,
				TargetRef: targetRef, PreviewJSON: previewJSON,
				CreatorSessionRef: sessionRef, State: approval.Proposed,
				CreatedAt: created, ExpiresAt: created.Add(5 * time.Minute),
			}
			return w.approvals.CreateProposal(req.Context(), proposal)
		})
		if errors.Is(err, errSessionInvalid) {
			writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
			return
		}
		if err != nil {
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "could not persist proposal"})
			return
		}
		writeJSON(out, http.StatusOK, map[string]any{
			"proposal_id": id, "expires_at": proposal.ExpiresAt,
			"preview": preview,
		})
	case "/api/approval/dispatch":
		var input struct {
			ProposalID string `json:"proposal_id"`
			ItemID     string `json:"item_id"`
		}
		if !decodeBody(out, req, &input) {
			return
		}
		if !w.matchesLiveTarget(input.ItemID) {
			writeJSON(out, http.StatusForbidden, map[string]string{"error": "live dispatch is authorized only for the exact target"})
			return
		}
		proposal, err := w.approvals.GetProposal(req.Context(), input.ProposalID)
		if err != nil {
			writeJSON(out, http.StatusNotFound, map[string]string{"error": "proposal not found"})
			return
		}
		if proposal.Action != store.EpisodeMetadataRefreshAction {
			writeJSON(out, http.StatusNotFound, map[string]string{"error": "proposal not found"})
			return
		}
		if proposal.CreatorSessionRef != sessionRef {
			writeJSON(out, http.StatusForbidden, map[string]string{"error": "proposal belongs to a different session"})
			return
		}
		preview, targetRef, previewJSON, err := w.exactEpisodePreview(req.Context(), input.ItemID)
		if err != nil || targetRef != proposal.TargetRef || previewJSON != proposal.PreviewJSON ||
			!time.Now().Before(proposal.ExpiresAt) {
			writeJSON(out, http.StatusConflict, map[string]string{"error": "preview changed or expired"})
			return
		}
		if preview.Server.Version != approval.SupportedJellyfinVersion {
			writeJSON(out, http.StatusForbidden, map[string]string{"error": "dispatch is not enabled for this Jellyfin version"})
			return
		}
		liveEnabled, err := w.approvals.LiveActionsEnabled(req.Context())
		if err != nil {
			writeJSON(out, http.StatusServiceUnavailable, map[string]string{"error": "could not read live-action state"})
			return
		}
		attemptID, err := randomToken()
		if err != nil {
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "could not create attempt"})
			return
		}
		evidence := approval.Evidence{
			AdminSessionValid: true, ExactPreview: true, Unexpired: true,
			DispatchChecksComplete: true, LiveActionsEnabled: liveEnabled,
			AllowlistVerified: true, ActorAuthorized: true,
			RateLimitAvailable: true, AuditAvailable: true,
		}
		err = w.auth.withValid(req, func(check func() (time.Time, bool)) error {
			return w.approvals.ClaimDispatch(req.Context(), proposal.ID, attemptID, sessionRef, evidence, check)
		})
		if errors.Is(err, errSessionInvalid) {
			writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
			return
		}
		if err != nil {
			writeJSON(out, http.StatusConflict, map[string]string{"error": "dispatch blocked"})
			return
		}
		status, err := w.jellyfin.RefreshItem(req.Context(), input.ItemID, jellyfin.RefreshOptions{
			MetadataRefreshMode: "Default", ImageRefreshMode: "None",
		})
		if err == nil && status == http.StatusNoContent {
			if err := w.approvals.TransitionProposal(req.Context(), proposal.ID, attemptID,
				approval.Accepted, sessionRef, "accepted", approval.Evidence{VerifiedAcceptance: true}, time.Now()); err != nil {
				writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "response could not be recorded"})
				return
			}
			writeJSON(out, http.StatusOK, map[string]string{"status": "accepted/unconfirmed"})
			return
		}
		var statusErr *httpclient.StatusError
		if errors.As(err, &statusErr) && statusErr.Code == http.StatusNotFound {
			if err := w.approvals.TransitionProposal(req.Context(), proposal.ID, attemptID,
				approval.Failed, sessionRef, "failed", approval.Evidence{DefiniteRejection: true}, time.Now()); err != nil {
				writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "response could not be recorded"})
				return
			}
			writeJSON(out, http.StatusOK, map[string]string{"status": "failed"})
			return
		}
		if err := w.approvals.TransitionProposal(req.Context(), proposal.ID, attemptID,
			approval.Unknown, sessionRef, "unknown", approval.Evidence{AmbiguousResponse: true}, time.Now()); err != nil {
			writeJSON(out, http.StatusInternalServerError, map[string]string{"error": "response could not be recorded"})
			return
		}
		writeJSON(out, http.StatusOK, map[string]string{"status": "unknown"})
	case "/api/approval/approve", "/api/approval/reject", "/api/approval/cancel":
		var input struct {
			ProposalID string `json:"proposal_id"`
			ItemID     string `json:"item_id"`
		}
		if !decodeBody(out, req, &input) {
			return
		}
		if req.URL.Path == "/api/approval/approve" && w.liveItemID != "" && !w.matchesLiveTarget(input.ItemID) {
			writeJSON(out, http.StatusForbidden, map[string]string{"error": "live dispatch is authorized only for the exact target"})
			return
		}
		proposal, err := w.approvals.GetProposal(req.Context(), input.ProposalID)
		if err != nil {
			writeJSON(out, http.StatusNotFound, map[string]string{"error": "proposal not found"})
			return
		}
		if proposal.Action != store.EpisodeMetadataRefreshAction {
			writeJSON(out, http.StatusNotFound, map[string]string{"error": "proposal not found"})
			return
		}
		if proposal.CreatorSessionRef != sessionRef {
			writeJSON(out, http.StatusForbidden, map[string]string{"error": "proposal belongs to a different session"})
			return
		}
		if req.URL.Path == "/api/approval/approve" {
			_, targetRef, previewJSON, err := w.exactEpisodePreview(req.Context(), input.ItemID)
			if err != nil || targetRef != proposal.TargetRef || previewJSON != proposal.PreviewJSON ||
				!time.Now().Before(proposal.ExpiresAt) {
				writeJSON(out, http.StatusConflict, map[string]string{"error": "preview changed or expired"})
				return
			}
			evidence := approval.Evidence{
				AdminSessionValid: true, ExactPreview: true, Unexpired: true,
			}
			err = w.auth.withValid(req, func(check func() (time.Time, bool)) error {
				now, valid := check()
				if !valid {
					return errSessionInvalid
				}
				return w.approvals.TransitionProposal(req.Context(), proposal.ID, "", approval.Approved,
					sessionRef, "approved", evidence, now)
			})
			if errors.Is(err, errSessionInvalid) {
				writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
				return
			}
			if err != nil {
				writeJSON(out, http.StatusConflict, map[string]string{"error": "proposal could not be approved"})
				return
			}
			writeJSON(out, http.StatusOK, map[string]string{"status": "approved"})
			return
		}
		to := approval.Rejected
		outcome := "rejected"
		if req.URL.Path == "/api/approval/cancel" {
			to, outcome = approval.Cancelled, "cancelled"
		}
		err = w.auth.withValid(req, func(check func() (time.Time, bool)) error {
			now, valid := check()
			if !valid {
				return errSessionInvalid
			}
			return w.approvals.TransitionProposal(req.Context(), proposal.ID, "", to,
				sessionRef, outcome, approval.Evidence{}, now)
		})
		if errors.Is(err, errSessionInvalid) {
			writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
			return
		}
		if err != nil {
			writeJSON(out, http.StatusConflict, map[string]string{"error": "proposal could not be changed"})
			return
		}
		writeJSON(out, http.StatusOK, map[string]string{"status": outcome})
	default:
		http.NotFound(out, req)
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Print("failed to write chat response")
	}
}

const pageStyle = `{{define "style"}}<style nonce="{{.}}">
body{font-family:system-ui,sans-serif;max-width:48rem;margin:2rem auto;padding:0 1rem;background:#fffaf2;color:#29221b}
main{min-height:45vh} .entry,pre{white-space:pre-wrap;overflow-wrap:anywhere} .entry{border-bottom:1px solid #ddd;padding:.7rem 0}
textarea,input,select{box-sizing:border-box;width:100%;font:inherit;padding:.4rem}input[type=checkbox]{width:auto}textarea{min-height:5rem}button{font:inherit;padding:.5rem 1rem;margin:.5rem .5rem 0 0}
</style>{{end}}`

const loginPage = `{{define "login"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Marmalade sign in</title>{{template "style" .}}</head><body><h1>Marmalade</h1>
<p><label for="password">Admin password</label></p>
<input id="password" type="password" autocomplete="current-password" maxlength="1024">
<div><button id="signin">Sign in</button></div><p id="status" role="alert"></p>
<script nonce="{{.}}">
const token={{.}},password=document.getElementById("password"),signin=document.getElementById("signin"),statusLine=document.getElementById("status");
async function login(){signin.disabled=true;statusLine.textContent="";try{const r=await fetch("/api/login",{method:"POST",headers:{"Content-Type":"application/json","X-Marmalade-Token":token},body:JSON.stringify({password:password.value})});if(r.ok){location.reload();return}const d=await r.json().catch(()=>({}));statusLine.textContent=d.error||"Sign in failed; reload the page and try again."}finally{signin.disabled=false}}
signin.onclick=login;password.onkeydown=e=>{if(e.key==="Enter")login()};password.focus();
</script></body></html>{{end}}`

const webPage = `{{define "chat"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Marmalade chat</title>{{template "style" .}}</head><body><h1>Marmalade</h1><p>Ask questions or, when enabled, request a series addition. Additions require confirmation and may start downloads. Selected service data is sent to OpenAI; chat history is stored locally for a limited time. Series searches may reach external metadata providers through Sonarr. Episode refresh dispatch remains restricted.</p>
<main id="messages" aria-live="polite"></main><textarea id="input" maxlength="4096" aria-label="Message"></textarea>
<div><button id="send">Send</button><button id="clear">New conversation</button><button id="logout">Sign out</button></div>
<section aria-label="Episode refresh"><h2>Preview an episode refresh</h2>
<label for="approvalItem">Jellyfin episode item ID</label><input id="approvalItem" maxlength="36" autocomplete="off">
<div><button id="propose">Preview exact episode</button></div><p id="approvalStatus" role="status"></p></section>
<script nonce="{{.}}">
const token={{.}},messages=document.getElementById("messages"),input=document.getElementById("input"),send=document.getElementById("send"),clear=document.getElementById("clear"),logout=document.getElementById("logout");
function add(who,text){const p=document.createElement("div");p.className="entry";p.textContent=who+": "+text;messages.appendChild(p)}
async function post(path,data){const r=await fetch(path,{method:"POST",headers:{"Content-Type":"application/json","X-Marmalade-Token":token},body:JSON.stringify(data)});if(r.status===401){location.reload();throw new Error("Sign in required")}const d=await r.json();if(!r.ok)throw Object.assign(new Error(d.error||"Request failed"),{tools:d.tools,answer:d.answer,code:d.code});return d}
send.onclick=async()=>{const text=input.value.trim();if(!text)return;input.value="";add("You",text);send.disabled=true;clear.disabled=true;try{const d=await post("/api/chat",{message:text});add("Marmalade",d.answer);if(d.confirmation)seriesConfirmation(d.confirmation)}catch(e){if(e.answer)add("Marmalade",e.answer);add("Error",e.message)}finally{send.disabled=false;clear.disabled=false}};
clear.onclick=async()=>{clear.disabled=true;send.disabled=true;try{await post("/api/reset",{});messages.replaceChildren()}catch(e){add("Error",e.message)}finally{clear.disabled=false;send.disabled=false}};
logout.onclick=async()=>{try{await post("/api/logout",{});location.reload()}catch(e){add("Error",e.message)}};
function seriesConfirmation(d){
  const card=document.createElement("section"),question=document.createElement("p"),status=document.createElement("p"),confirm=document.createElement("button"),cancel=document.createElement("button");
  card.className="entry";question.textContent="Add "+d.title+(d.year?" ("+d.year+")":"")+"? Searching for missing episodes may start downloads.";status.setAttribute("role","status");confirm.textContent="Add series";cancel.textContent="Cancel";card.append(question);
  let who=null;
  if(d.requesters){const label=document.createElement("label");who=document.createElement("select");who.add(new Option("Choose a name",""));for(const name of d.requesters)who.add(new Option(name,name));label.append("Who's asking?",who);card.append(label)}
  card.append(confirm,cancel,status);messages.appendChild(card);
  async function decide(action){const sending=action==="live-confirm-add",body={proposal_id:d.proposal_id};if(sending&&who){if(!who.value){status.textContent="Choose who is asking first.";return}body.requester=who.value}confirm.disabled=true;cancel.disabled=true;status.textContent="Working...";try{const result=await post("/api/series-add/"+action,body);status.textContent=result.status==="accepted"?"Sonarr accepted the addition; downloads and import are not yet confirmed.":result.status==="unknown"?"The outcome is unknown. Check Sonarr before trying again.":"Cancelled; nothing was added."}catch(e){const known=e.code==="series_already_exists"||e.code==="not_added"||e.code==="requester_required";status.textContent=known||!sending?e.message:"Could not confirm the outcome. Check Sonarr before trying again. "+e.message;if(!sending||e.code==="requester_required"){confirm.disabled=false;cancel.disabled=false}}}
  confirm.onclick=()=>decide("live-confirm-add");cancel.onclick=()=>decide("live-cancel");
}
const approvalItem=document.getElementById("approvalItem"),propose=document.getElementById("propose"),approvalStatus=document.getElementById("approvalStatus");
function proposalCard(item,d){
  const card=document.createElement("section"),title=document.createElement("strong"),preview=document.createElement("pre"),status=document.createElement("p"),buttons=document.createElement("div");
  card.className="entry";title.textContent="Episode refresh proposal";preview.textContent=JSON.stringify(d.preview,null,2);status.setAttribute("role","status");status.textContent="Review the exact preview before approving.";card.append(title,preview,status,buttons);messages.appendChild(card);
  let state="proposed",busy=false;
  function render(){buttons.replaceChildren();if(state==="proposed"){button("Approve","approve");button("Reject","reject");button("Cancel","cancel")}else if(state==="approved"){button("Dispatch refresh","dispatch");button("Cancel","cancel")}}
  function button(label,action){const b=document.createElement("button");b.textContent=label;b.disabled=busy;b.onclick=async()=>{busy=true;render();status.textContent="Working...";try{const result=await post("/api/approval/"+action,{item_id:item,proposal_id:d.proposal_id});state=result.status;status.textContent=result.status==="accepted/unconfirmed"?"Accepted by Jellyfin; completion is not confirmed.":result.status}catch(e){if(action==="dispatch"){state="unknown";status.textContent="Dispatch outcome may be unknown; do not retry. "+e.message}else{status.textContent=e.message}}finally{busy=false;render()}};buttons.appendChild(b)}
  render()
}
propose.onclick=async()=>{const item=approvalItem.value.trim();approvalStatus.textContent="";propose.disabled=true;try{const d=await post("/api/approval/propose",{item_id:item});proposalCard(item,d);approvalStatus.textContent="Preview added to the conversation."}catch(e){approvalStatus.textContent=e.message}finally{propose.disabled=false}};
</script></body></html>{{end}}`
