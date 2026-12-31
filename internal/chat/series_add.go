package chat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tmeazell1/marmalade/internal/addgate"
	"github.com/tmeazell1/marmalade/internal/approval"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
	"github.com/tmeazell1/marmalade/internal/store"
)

const reviewedSonarrVersion = "4.0.19.2979"

type seriesAddChoice struct {
	ID    int    `json:"id"`
	Label string `json:"label"`
}

type seriesAddOptions struct {
	Profiles     []seriesAddChoice `json:"profiles"`
	Destinations []seriesAddChoice `json:"destinations"`
	LiveTVDBID   int               `json:"live_tvdb_id,omitempty"`
	LiveEnabled  bool              `json:"live_enabled"`
	rootPaths    map[int]string
}

func (w *Web) seriesAddOptions(ctx context.Context) (seriesAddOptions, error) {
	profiles, err := w.sonarr.QualityProfiles(ctx)
	if err != nil {
		return seriesAddOptions{}, err
	}
	roots, err := w.sonarr.RootFolders(ctx)
	if err != nil {
		return seriesAddOptions{}, err
	}
	if len(profiles) > 100 || len(roots) > 100 {
		return seriesAddOptions{}, fmt.Errorf("too many series options")
	}
	options := seriesAddOptions{Profiles: []seriesAddChoice{}, Destinations: []seriesAddChoice{}, rootPaths: make(map[int]string)}
	seenProfiles, seenRoots := map[int]bool{}, map[int]bool{}
	for _, profile := range profiles {
		name := strings.TrimSpace(profile.Name)
		if profile.ID <= 0 || seenProfiles[profile.ID] || name == "" || !utf8.ValidString(name) ||
			utf8.RuneCountInString(name) > 256 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return seriesAddOptions{}, fmt.Errorf("invalid quality profile")
		}
		seenProfiles[profile.ID] = true
		options.Profiles = append(options.Profiles, seriesAddChoice{profile.ID, w.redact(name)})
	}
	for _, root := range roots {
		if root.ID <= 0 || seenRoots[root.ID] || strings.TrimSpace(root.Path) == "" ||
			strings.ContainsAny(root.Path, "\x00\r\n") || root.Accessible == nil {
			return seriesAddOptions{}, fmt.Errorf("invalid destination")
		}
		seenRoots[root.ID] = true
		if *root.Accessible {
			options.rootPaths[root.ID] = root.Path
			options.Destinations = append(options.Destinations, seriesAddChoice{
				root.ID, fmt.Sprintf("Destination #%d (path hidden)", root.ID),
			})
		}
	}
	if len(options.Profiles) == 0 || len(options.Destinations) == 0 {
		return seriesAddOptions{}, fmt.Errorf("series options are unavailable")
	}
	options.LiveTVDBID = w.liveSeriesTVDBID
	options.LiveEnabled = w.defaultSeriesAdds
	return options, nil
}

func findSeriesAddChoice(choices []seriesAddChoice, id int) (seriesAddChoice, bool) {
	for _, choice := range choices {
		if choice.ID == id {
			return choice, true
		}
	}
	return seriesAddChoice{}, false
}

func (w *Web) defaultSeriesAddInput(ctx context.Context, tvdbID int) (seriesAddInput, error) {
	options, err := w.seriesAddOptions(ctx)
	if err != nil {
		return seriesAddInput{}, errors.New("could not load Sonarr series settings")
	}
	profileID := 0
	for _, profile := range options.Profiles {
		if strings.EqualFold(strings.TrimSpace(profile.Label), "Any") {
			if profileID != 0 {
				return seriesAddInput{}, errors.New("the Any quality profile is ambiguous in Sonarr")
			}
			profileID = profile.ID
		}
	}
	if profileID == 0 {
		return seriesAddInput{}, errors.New("the Any quality profile is unavailable in Sonarr")
	}
	if _, ok := findSeriesAddChoice(options.Destinations, 1); !ok {
		return seriesAddInput{}, errors.New("destination 1 is unavailable in Sonarr")
	}
	yes := true
	return seriesAddInput{TVDBID: tvdbID, ProfileID: profileID, DestinationID: 1,
		Monitor: "all", MonitorNew: "all", SeasonFolder: &yes, SearchMissing: &yes}, nil
}

type seriesAddInput struct {
	TVDBID        int    `json:"tvdb_id"`
	ProfileID     int    `json:"profile_id"`
	DestinationID int    `json:"destination_id"`
	Monitor       string `json:"monitor"`
	MonitorNew    string `json:"monitor_new_items"`
	SeasonFolder  *bool  `json:"season_folder"`
	SearchMissing *bool  `json:"search_missing"`
}

func (input seriesAddInput) valid() bool {
	return input.TVDBID > 0 && input.TVDBID <= 2147483647 && input.ProfileID > 0 && input.DestinationID > 0 &&
		(input.Monitor == "all" || input.Monitor == "none") &&
		(input.MonitorNew == "all" || input.MonitorNew == "none") &&
		input.SeasonFolder != nil && input.SearchMissing != nil &&
		(input.Monitor != "none" || !*input.SearchMissing)
}

type seriesAddPreview struct {
	PreviewOnly     bool            `json:"preview_only"`
	TVDBID          int             `json:"tvdb_id"`
	Title           string          `json:"title"`
	Year            int             `json:"year"`
	SeriesType      string          `json:"series_type"`
	KnownSeasons    []int           `json:"known_seasons"`
	Profile         seriesAddChoice `json:"profile"`
	Destination     seriesAddChoice `json:"destination"`
	Monitor         string          `json:"monitor"`
	MonitorNew      string          `json:"monitor_new_items"`
	SeasonFolder    bool            `json:"season_folder"`
	SearchMissing   bool            `json:"search_missing"`
	ReviewedVersion bool            `json:"reviewed_version"`
	Notice          string          `json:"notice"`
}

func prepareSeriesAddRequest(item sonarr.SeriesAddCandidate, input seriesAddInput, rootPath string) sonarr.SeriesAddRequest {
	return sonarr.SeriesAddRequest{
		Title: strings.TrimSpace(item.Title), TVDBID: item.TVDBID, QualityProfileID: input.ProfileID,
		RootFolderPath: rootPath, SeriesType: item.SeriesType, SeasonFolder: *input.SeasonFolder,
		Monitored: input.Monitor != "none", MonitorNewItems: input.MonitorNew, Tags: []int{},
		AddOptions: sonarr.SeriesAddRequestOptions{
			Monitor: input.Monitor, SearchForMissingEpisodes: *input.SearchMissing,
			SearchForCutoffUnmetEpisodes: false,
		},
	}
}

var errSeriesAlreadyManaged = errors.New("series is already listed in Sonarr")

func (w *Web) buildSeriesAddPreview(ctx context.Context, input seriesAddInput) (seriesAddPreview, *sonarr.SeriesAddRequest, error) {
	if !input.valid() {
		return seriesAddPreview{}, nil, fmt.Errorf("invalid series preview settings")
	}
	status, err := w.sonarr.SystemStatus(ctx)
	if err != nil {
		return seriesAddPreview{}, nil, err
	}
	reviewedVersion := status.AppName == "Sonarr" && status.Version == reviewedSonarrVersion
	options, err := w.seriesAddOptions(ctx)
	if err != nil {
		return seriesAddPreview{}, nil, err
	}
	profile, ok := findSeriesAddChoice(options.Profiles, input.ProfileID)
	if !ok {
		return seriesAddPreview{}, nil, fmt.Errorf("selected profile is unavailable")
	}
	destination, ok := findSeriesAddChoice(options.Destinations, input.DestinationID)
	if !ok {
		return seriesAddPreview{}, nil, fmt.Errorf("selected destination is unavailable")
	}
	managed, err := w.sonarr.Series(ctx)
	if err != nil {
		return seriesAddPreview{}, nil, err
	}
	for _, item := range managed {
		if item.ID <= 0 || item.TVDBID <= 0 || strings.TrimSpace(item.Title) == "" {
			return seriesAddPreview{}, nil, fmt.Errorf("incomplete Sonarr series list")
		}
		if item.TVDBID == input.TVDBID {
			return seriesAddPreview{}, nil, errSeriesAlreadyManaged
		}
	}
	matches, err := w.sonarr.LookupSeriesByTVDBID(ctx, input.TVDBID)
	if err != nil {
		return seriesAddPreview{}, nil, err
	}
	if len(matches) != 1 {
		return seriesAddPreview{}, nil, fmt.Errorf("series lookup is ambiguous")
	}
	item := matches[0]
	name := strings.TrimSpace(item.Title)
	if item.TVDBID != input.TVDBID || name == "" || !utf8.ValidString(name) ||
		utf8.RuneCountInString(name) > 256 || strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		item.Year < 0 || item.Year > 9999 || item.Seasons == nil || len(item.Seasons) > 200 ||
		(item.SeriesType != "standard" && item.SeriesType != "daily" && item.SeriesType != "anime") {
		return seriesAddPreview{}, nil, fmt.Errorf("invalid series candidate")
	}
	seasons := make([]int, 0, len(item.Seasons))
	seen := map[int]bool{}
	for _, season := range item.Seasons {
		if season.Number == nil || *season.Number < 0 || *season.Number > 10000 || seen[*season.Number] {
			return seriesAddPreview{}, nil, fmt.Errorf("invalid series seasons")
		}
		seen[*season.Number] = true
		seasons = append(seasons, *season.Number)
	}
	sort.Ints(seasons)
	preview := seriesAddPreview{
		PreviewOnly: true, TVDBID: item.TVDBID, Title: w.redact(name), Year: item.Year,
		SeriesType: item.SeriesType, KnownSeasons: seasons, Profile: profile, Destination: destination,
		Monitor: input.Monitor, MonitorNew: input.MonitorNew, SeasonFolder: *input.SeasonFolder,
		SearchMissing: *input.SearchMissing, ReviewedVersion: reviewedVersion,
		Notice: "Planning preview only: nothing was added or approved. In Sonarr 4.0.19.2979, monitoring all excludes specials (season 0); future season behavior also depends on the series and season state. Adding queues a metadata refresh that attempts a disk scan; a search may start downloads. These effects have not been verified on your server. A missing TVDB match does not prove there is no duplicate. This preview can become stale and cannot authorize an add.",
	}
	if reviewedVersion {
		draft := prepareSeriesAddRequest(item, input, options.rootPaths[input.DestinationID])
		preview.Title = w.redact(draft.Title)
		preview.TVDBID = draft.TVDBID
		preview.SeriesType = draft.SeriesType
		preview.Profile.ID = draft.QualityProfileID
		preview.Monitor = draft.AddOptions.Monitor
		preview.MonitorNew = draft.MonitorNewItems
		preview.SeasonFolder = draft.SeasonFolder
		preview.SearchMissing = draft.AddOptions.SearchForMissingEpisodes
		return preview, &draft, nil
	}
	return preview, nil, nil
}

func (w *Web) handleSeriesAddPreview(out http.ResponseWriter, req *http.Request) {
	if w.sonarr == nil || w.redact == nil || w.seriesKey == "" {
		writeJSON(out, http.StatusServiceUnavailable, map[string]string{"error": "series preview unavailable"})
		return
	}
	var data any
	var err error
	if req.URL.Path == "/api/series-add/propose" || req.URL.Path == "/api/series-add/live-propose" {
		w.handleSeriesAddPropose(out, req)
		return
	}
	if req.URL.Path == "/api/series-add/confirm" || req.URL.Path == "/api/series-add/cancel" ||
		req.URL.Path == "/api/series-add/live-approve" || req.URL.Path == "/api/series-add/live-cancel" ||
		req.URL.Path == "/api/series-add/live-dispatch" || req.URL.Path == "/api/series-add/live-confirm-add" {
		w.handleSeriesAddDecision(out, req)
		return
	}
	if req.URL.Path == "/api/series-add/options" {
		var input struct{}
		if !decodeBody(out, req, &input) {
			return
		}
		data, err = w.seriesAddOptions(req.Context())
	} else {
		var input seriesAddInput
		if !decodeBody(out, req, &input) {
			return
		}
		if !input.valid() {
			writeJSON(out, http.StatusBadRequest, map[string]string{"error": "invalid series preview settings"})
			return
		}
		data, _, err = w.buildSeriesAddPreview(req.Context(), input)
	}
	status := http.StatusOK
	if err != nil {
		if errors.Is(err, errSeriesAlreadyManaged) {
			status = http.StatusConflict
			data = map[string]string{"error": "series is already listed in Sonarr"}
		} else {
			status = http.StatusBadGateway
			data = map[string]string{"error": "could not build series preview; check Sonarr and the selected settings"}
		}
	}
	err = w.auth.withValid(req, func(check func() (time.Time, bool)) error {
		if _, valid := check(); !valid {
			return errSessionInvalid
		}
		writeJSON(out, status, data)
		return nil
	})
	if errors.Is(err, errSessionInvalid) {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
	}
}

type seriesAddSnapshot struct {
	Input         seriesAddInput   `json:"input"`
	Preview       seriesAddPreview `json:"preview"`
	RequestDigest string           `json:"request_digest"`
	EndpointRef   string           `json:"endpoint_ref,omitempty"`
}

func liveSeriesPreview(preview seriesAddPreview) seriesAddPreview {
	preview.PreviewOnly = false
	preview.Notice = "Live proposal: nothing has been added yet. Approval followed by dispatch sends one real add to Sonarr. Adding queues a metadata refresh and disk scan; searching for missing episodes may start downloads. Monitoring all excludes specials. Verify the destination ID in Sonarr. External writers may race this check. If the outcome is unknown, check Sonarr and do not retry automatically."
	return preview
}

func (w *Web) liveSeriesEndpoint() (string, error) {
	if (!w.defaultSeriesAdds && w.liveSeriesTVDBID <= 0) || w.seriesEndpointRef == "" {
		return "", fmt.Errorf("live series rollout unavailable")
	}
	ref, err := w.sonarr.LiveSeriesEndpointReference()
	if err != nil || ref != w.seriesEndpointRef {
		return "", fmt.Errorf("live series endpoint changed")
	}
	return ref, nil
}

func (w *Web) seriesAddDigest(draft *sonarr.SeriesAddRequest) (string, error) {
	raw, err := json.Marshal(draft)
	if err != nil {
		return "", fmt.Errorf("could not encode series draft")
	}
	mac := hmac.New(sha256.New, []byte(w.seriesKey))
	_, _ = mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (w *Web) seriesAddReply(out http.ResponseWriter, req *http.Request, status int, data any) {
	err := w.auth.withValid(req, func(check func() (time.Time, bool)) error {
		if _, valid := check(); !valid {
			return errSessionInvalid
		}
		writeJSON(out, status, data)
		return nil
	})
	if errors.Is(err, errSessionInvalid) {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
	}
}

func (w *Web) handleSeriesAddPropose(out http.ResponseWriter, req *http.Request) {
	var input seriesAddInput
	if !decodeBody(out, req, &input) {
		return
	}
	result, status, err := w.createSeriesProposal(req, input, req.URL.Path == "/api/series-add/live-propose")
	if err != nil {
		w.seriesAddReply(out, req, status, map[string]string{"error": err.Error()})
		return
	}
	w.seriesAddReply(out, req, http.StatusOK, result)
}

type seriesProposalResult struct {
	ProposalID string           `json:"proposal_id"`
	ExpiresAt  time.Time        `json:"expires_at"`
	Preview    seriesAddPreview `json:"preview"`
}

func (w *Web) createSeriesProposal(req *http.Request, input seriesAddInput, live bool) (seriesProposalResult, int, error) {
	fail := func(status int, message string) (seriesProposalResult, int, error) {
		return seriesProposalResult{}, status, errors.New(message)
	}
	if w.approvals == nil {
		return fail(http.StatusServiceUnavailable, "proposal storage unavailable")
	}
	if !input.valid() {
		return fail(http.StatusBadRequest, "invalid series preview settings")
	}
	var endpointRef string
	if live {
		var err error
		endpointRef, err = w.liveSeriesEndpoint()
		if err != nil || (!w.defaultSeriesAdds && (input.TVDBID != w.liveSeriesTVDBID || *input.SearchMissing)) {
			return fail(http.StatusForbidden, "live series target is not authorized or search is enabled")
		}
	}
	preview, draft, err := w.buildSeriesAddPreview(req.Context(), input)
	if err != nil {
		if errors.Is(err, errSeriesAlreadyManaged) {
			return seriesProposalResult{}, http.StatusConflict, errSeriesAlreadyManaged
		}
		return fail(http.StatusBadGateway, "could not prepare series proposal")
	}
	if draft == nil {
		return fail(http.StatusUnprocessableEntity, "Sonarr version is not supported for series proposals")
	}
	if live {
		if !draft.ValidForInitialAdd() {
			return fail(http.StatusUnprocessableEntity, "series settings are not supported for a live add")
		}
		if err := w.checkSeriesStorage(req.Context(), draft); err != nil {
			return seriesProposalResult{}, http.StatusConflict, err
		}
		preview = liveSeriesPreview(preview)
	}
	digest, err := w.seriesAddDigest(draft)
	if err != nil {
		return fail(http.StatusInternalServerError, "could not prepare series proposal")
	}
	raw, err := json.Marshal(seriesAddSnapshot{Input: input, Preview: preview, RequestDigest: digest, EndpointRef: endpointRef})
	if err != nil {
		return fail(http.StatusInternalServerError, "could not prepare series proposal")
	}
	id, err := randomToken()
	if err != nil {
		return fail(http.StatusInternalServerError, "could not prepare series proposal")
	}
	sessionRef := w.auth.sessionRef(req)
	var result seriesProposalResult
	err = w.auth.withValid(req, func(check func() (time.Time, bool)) error {
		created, valid := check()
		if !valid {
			return errSessionInvalid
		}
		action := store.SonarrSeriesAddAction
		if live {
			action = store.SonarrSeriesAddLiveAction
		}
		proposal := store.ApprovalProposal{
			ID: id, Action: action, TargetRef: fmt.Sprintf("sonarr:tvdb:%d", input.TVDBID),
			PreviewJSON: string(raw), CreatorSessionRef: sessionRef, State: approval.Proposed,
			CreatedAt: created, ExpiresAt: created.Add(5 * time.Minute),
		}
		var err error
		if live {
			err = w.approvals.CreateLiveSeriesProposalChecked(req.Context(), proposal, check)
		} else {
			err = w.approvals.CreateProposalChecked(req.Context(), proposal, check)
		}
		if err != nil {
			return err
		}
		result = seriesProposalResult{ProposalID: id, ExpiresAt: proposal.ExpiresAt, Preview: preview}
		return nil
	})
	if errors.Is(err, errSessionInvalid) || errors.Is(err, store.ErrApprovalSessionExpired) {
		return fail(http.StatusUnauthorized, "sign in required")
	} else if errors.Is(err, approval.ErrExpiredProposal) {
		return fail(http.StatusConflict, "series proposal expired")
	} else if err != nil {
		return fail(http.StatusInternalServerError, "could not persist series proposal")
	}
	return result, http.StatusOK, nil
}

func (w *Web) handleSeriesAddDecision(out http.ResponseWriter, req *http.Request) {
	if w.approvals == nil {
		writeJSON(out, http.StatusServiceUnavailable, map[string]string{"error": "proposal storage unavailable"})
		return
	}
	var input struct {
		ProposalID string `json:"proposal_id"`
		Requester  string `json:"requester"`
	}
	if !decodeBody(out, req, &input) {
		return
	}
	if input.ProposalID == "" || len(input.ProposalID) > 128 {
		writeJSON(out, http.StatusBadRequest, map[string]string{"error": "invalid series proposal"})
		return
	}
	sessionRef := w.auth.sessionRef(req)
	proposal, err := w.approvals.GetProposal(req.Context(), input.ProposalID)
	live := strings.HasPrefix(req.URL.Path, "/api/series-add/live-")
	expectedAction := store.SonarrSeriesAddAction
	if live {
		expectedAction = store.SonarrSeriesAddLiveAction
	}
	if errors.Is(err, store.ErrProposalNotFound) || (err == nil && (proposal.Action != expectedAction || proposal.CreatorSessionRef != sessionRef)) {
		w.seriesAddReply(out, req, http.StatusNotFound, map[string]string{"error": "series proposal not found"})
		return
	}
	if err != nil {
		w.seriesAddReply(out, req, http.StatusServiceUnavailable, map[string]string{"error": "series proposal storage unavailable"})
		return
	}
	// Validate before changing state so a missing choice can simply be retried.
	requesterTag := ""
	sends := req.URL.Path == "/api/series-add/live-dispatch" || req.URL.Path == "/api/series-add/live-confirm-add"
	if sends && w.household.Configured() {
		var known bool
		if requesterTag, known = w.household.TagLabel(input.Requester); !known {
			w.seriesAddReply(out, req, http.StatusBadRequest, map[string]string{"error": "Choose who is asking before adding.", "code": "requester_required"})
			return
		}
	} else if input.Requester != "" {
		w.seriesAddReply(out, req, http.StatusBadRequest, map[string]string{"error": "invalid series proposal"})
		return
	}
	to, outcome := approval.Cancelled, "cancelled"
	evidence := approval.Evidence{}
	var draft *sonarr.SeriesAddRequest
	var endpointRef string
	var auditBeforeCheck int64
	if req.URL.Path == "/api/series-add/confirm" || req.URL.Path == "/api/series-add/live-approve" ||
		req.URL.Path == "/api/series-add/live-dispatch" || req.URL.Path == "/api/series-add/live-confirm-add" {
		var snapshot seriesAddSnapshot
		if json.Unmarshal([]byte(proposal.PreviewJSON), &snapshot) != nil || !snapshot.Input.valid() ||
			proposal.TargetRef != fmt.Sprintf("sonarr:tvdb:%d", snapshot.Input.TVDBID) {
			w.seriesAddReply(out, req, http.StatusConflict, map[string]string{"error": "series proposal is invalid"})
			return
		}
		if live {
			endpointRef, err = w.liveSeriesEndpoint()
			if err != nil || endpointRef != snapshot.EndpointRef ||
				(!w.defaultSeriesAdds && (snapshot.Input.TVDBID != w.liveSeriesTVDBID || *snapshot.Input.SearchMissing)) {
				w.seriesAddReply(out, req, http.StatusConflict, map[string]string{"error": "live series authorization changed; prepare a new proposal"})
				return
			}
		}
		if req.URL.Path == "/api/series-add/live-confirm-add" {
			defaults, defaultsErr := w.defaultSeriesAddInput(req.Context(), snapshot.Input.TVDBID)
			if defaultsErr != nil || !reflect.DeepEqual(defaults, snapshot.Input) {
				w.seriesAddReply(out, req, http.StatusConflict, map[string]string{"error": "series defaults changed or are unavailable; ask to add the series again"})
				return
			}
		}
		if w.defaultSeriesAdds && (req.URL.Path == "/api/series-add/live-confirm-add" || req.URL.Path == "/api/series-add/live-dispatch") {
			auditBeforeCheck, err = w.approvals.SeriesAddAuditWatermark(req.Context())
			if err != nil {
				w.seriesAddReply(out, req, http.StatusServiceUnavailable, map[string]string{"error": "could not check previous series additions"})
				return
			}
		}
		var preview seriesAddPreview
		preview, draft, err = w.buildSeriesAddPreview(req.Context(), snapshot.Input)
		if errors.Is(err, errSeriesAlreadyManaged) {
			w.seriesAddReply(out, req, http.StatusConflict, map[string]string{"error": "This series is already in Sonarr.", "code": "series_already_exists"})
			return
		}
		if live {
			preview = liveSeriesPreview(preview)
		}
		digest := ""
		if err == nil && draft != nil {
			digest, err = w.seriesAddDigest(draft)
		}
		if err != nil || draft == nil || !reflect.DeepEqual(preview, snapshot.Preview) ||
			!hmac.Equal([]byte(digest), []byte(snapshot.RequestDigest)) || (live && !draft.ValidForInitialAdd()) {
			w.seriesAddReply(out, req, http.StatusConflict, map[string]string{"error": "series preview changed or is unavailable; prepare a new plan"})
			return
		}
		to, outcome = approval.Approved, "approved"
		evidence = approval.Evidence{AdminSessionValid: true, ExactPreview: true}
	}
	if req.URL.Path == "/api/series-add/live-dispatch" {
		w.dispatchLiveSeriesAdd(out, req, proposal, sessionRef, endpointRef, draft, auditBeforeCheck, requesterTag)
		return
	}
	err = w.auth.withValid(req, func(check func() (time.Time, bool)) error {
		now, valid := check()
		if !valid {
			return errSessionInvalid
		}
		if err := w.approvals.TransitionProposalChecked(req.Context(), proposal.ID, "", to, sessionRef, outcome, evidence, now, check); err != nil {
			return err
		}
		if req.URL.Path != "/api/series-add/live-confirm-add" {
			writeJSON(out, http.StatusOK, map[string]string{"status": outcome})
		}
		return nil
	})
	if errors.Is(err, errSessionInvalid) || errors.Is(err, store.ErrApprovalSessionExpired) {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
	} else if err != nil {
		writeJSON(out, http.StatusConflict, map[string]string{"error": "series proposal could not be changed"})
	} else if req.URL.Path == "/api/series-add/live-confirm-add" {
		w.dispatchLiveSeriesAdd(out, req, proposal, sessionRef, endpointRef, draft, auditBeforeCheck, requesterTag)
	}
}

func (w *Web) checkSeriesStorage(ctx context.Context, draft *sonarr.SeriesAddRequest) error {
	if w.quota != nil {
		return addgate.CheckQuota(ctx, w.quota, w.minFreePercent)
	}
	return addgate.CheckStorage(ctx, w.sonarr, draft.RootFolderPath, w.minFreePercent)
}

func (w *Web) dispatchLiveSeriesAdd(out http.ResponseWriter, req *http.Request, proposal store.ApprovalProposal,
	sessionRef, endpointRef string, draft *sonarr.SeriesAddRequest, auditBeforeCheck int64, requesterTag string) {
	notAdded := func(message string) {
		w.seriesAddReply(out, req, http.StatusConflict, map[string]string{"error": message, "code": "not_added"})
	}
	// Both checks precede the durable claim so a failure cannot leave a blocking attempt.
	if err := w.checkSeriesStorage(req.Context(), draft); err != nil {
		notAdded(err.Error())
		return
	}
	tagged := *draft
	if requesterTag != "" {
		err := w.auth.withValid(req, func(check func() (time.Time, bool)) error {
			if _, valid := check(); !valid {
				return errSessionInvalid
			}
			return nil
		})
		if err != nil {
			writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
			return
		}
		tagID, err := w.sonarr.EnsureTag(req.Context(), requesterTag)
		if err != nil {
			notAdded("Could not tag the series for the person asking, so nothing was added. Ask to add it again.")
			return
		}
		tagged.Tags = []int{tagID}
	}
	attemptID, err := randomToken()
	if err != nil {
		w.seriesAddReply(out, req, http.StatusInternalServerError, map[string]string{"error": "could not prepare dispatch"})
		return
	}
	evidence := approval.Evidence{
		AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
		LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true,
		RateLimitAvailable: true, AuditAvailable: true,
	}
	err = w.auth.withValid(req, func(check func() (time.Time, bool)) error {
		if _, valid := check(); !valid {
			return errSessionInvalid
		}
		if w.defaultSeriesAdds {
			return w.approvals.ClaimDefaultSeriesAdd(req.Context(), proposal.ID, attemptID, sessionRef, endpointRef, evidence, check, auditBeforeCheck, requesterTag)
		}
		return w.approvals.ClaimSeriesAdd(req.Context(), proposal.ID, attemptID, sessionRef, endpointRef, evidence, check, requesterTag)
	})
	if errors.Is(err, errSessionInvalid) || errors.Is(err, store.ErrApprovalSessionExpired) {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	if err != nil {
		w.seriesAddReply(out, req, http.StatusConflict, map[string]string{"error": "series dispatch was not authorized, was already attempted, or another dispatch needs review. If this keeps happening, ask the owner to run: marmalade additions"})
		return
	}
	_, sendErr := w.sonarr.AddSeries(req.Context(), tagged)
	state, outcome := approval.Accepted, "accepted"
	resultEvidence := approval.Evidence{VerifiedAcceptance: true}
	if sendErr != nil {
		state, outcome = approval.Unknown, "unknown"
		resultEvidence = approval.Evidence{AmbiguousResponse: true}
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), 5*time.Second)
	defer cancel()
	if err := w.approvals.TransitionProposal(recordCtx, proposal.ID, attemptID, state, sessionRef, outcome, resultEvidence, time.Now()); err != nil {
		w.seriesAddReply(out, req, http.StatusInternalServerError, map[string]string{"error": "dispatch outcome could not be recorded; check Sonarr and do not retry"})
		return
	}
	w.seriesAddReply(out, req, http.StatusOK, map[string]string{"status": outcome})
}
