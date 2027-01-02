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
	"github.com/tmeazell1/marmalade/internal/tools"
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

// resolveHouseholdSeries never trusts the model's selection as a service identifier.
func (w *Web) resolveHouseholdSeries(ctx context.Context, title string, year int) (int, error) {
	if w.sonarr == nil || title == "" || strings.TrimSpace(title) != title || !utf8.ValidString(title) ||
		utf8.RuneCountInString(title) > 128 || strings.ContainsAny(title, `/\`) ||
		strings.IndexFunc(title, unicode.IsControl) >= 0 || year < 0 || year > 9999 {
		return 0, errors.New("invalid series selection")
	}
	items, err := w.sonarr.LookupSeries(ctx, title)
	if err != nil {
		return 0, errors.New("could not search for the series")
	}
	found := 0
	for _, item := range items {
		if item.TVDBID <= 0 || int64(item.TVDBID) > 2147483647 || strings.TrimSpace(item.Title) == "" ||
			item.Year < 0 || item.Year > 9999 {
			return 0, errors.New("series search returned an invalid result")
		}
		if strings.EqualFold(strings.TrimSpace(item.Title), title) && item.Year == year {
			if found != 0 {
				return 0, errors.New("series selection is ambiguous")
			}
			found = item.TVDBID
		}
	}
	if found == 0 {
		return 0, errors.New("series selection was not found")
	}
	return found, nil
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
var errSeriesPaused = errors.New("series additions are paused")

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

type seriesProposalActor struct {
	sessionRef string
	withValid  func(func(func() (time.Time, bool)) error) error
	household  *store.HouseholdActionPrincipal
	requester  string
}

func (w *Web) adminSeriesActor(req *http.Request) seriesProposalActor {
	return seriesProposalActor{
		sessionRef: w.auth.sessionRef(req),
		withValid: func(action func(func() (time.Time, bool)) error) error {
			return w.auth.withValid(req, action)
		},
	}
}

func seriesActorReply(out http.ResponseWriter, actor seriesProposalActor, status int, data map[string]string) {
	if actor.household != nil && status >= 400 {
		switch data["code"] {
		case "series_already_exists":
			data = map[string]string{"error": "This series is already in Sonarr.", "code": "series_already_exists"}
		case "not_added":
		case "unknown":
			data = map[string]string{"error": "It is not clear whether the series was added. Do not retry; ask the owner to check.", "code": "unknown"}
		default:
			data = map[string]string{"error": "The request could not be completed. Ask the owner for help."}
		}
	}
	err := actor.withValid(func(check func() (time.Time, bool)) error {
		if _, ok := check(); !ok {
			return errSessionInvalid
		}
		writeJSON(out, status, data)
		return nil
	})
	if err != nil {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
	}
}

// seriesAddsOpen reports whether the household page should offer additions.
func (w *Web) seriesAddsOpen(ctx context.Context) bool {
	if !w.defaultSeriesAdds || w.approvals == nil {
		return false
	}
	enabled, err := w.approvals.DefaultSeriesAddsEnabled(ctx, w.seriesEndpointRef)
	return err == nil && enabled
}

type householdSeriesSelection struct {
	title string
	year  int
}

type householdSeriesTurn struct {
	proposal       *seriesProposalResult
	alreadyManaged bool
	blockedReason  string
	paused         bool
}

func (w *Web) householdTurn(ctx context.Context, auth *familyAuth, token string) (context.Context, *householdSeriesTurn, error) {
	if auth == nil || !w.defaultSeriesAdds || w.approvals == nil || w.sonarr == nil || w.redact == nil || w.seriesKey == "" {
		return nil, nil, errors.New("household series additions are unavailable")
	}
	principal, ok := auth.principalToken(token)
	if !ok {
		return nil, nil, errSessionInvalid
	}
	actor, err := auth.seriesActor(token)
	if err != nil {
		return nil, nil, err
	}
	turn := &householdSeriesTurn{}
	ctx = tools.WithFamilyUser(ctx, principal.userID)
	ctx = tools.WithHouseholdSeriesRequest(ctx, func(ctx context.Context, title string, year int) error {
		proposal, _, err := w.prepareHouseholdSeries(ctx, actor, title, year)
		if err != nil {
			turn.alreadyManaged = errors.Is(err, errSeriesAlreadyManaged)
			turn.paused = errors.Is(err, errSeriesPaused)
			var blocked *addgate.Blocked
			if errors.As(err, &blocked) {
				turn.blockedReason = blocked.Reason
			}
			return err
		}
		turn.proposal = &proposal
		return nil
	})
	return ctx, turn, nil
}

func (w *Web) prepareHouseholdSeries(ctx context.Context, actor seriesProposalActor, title string, year int) (seriesProposalResult, int, error) {
	if w.approvals == nil {
		return seriesProposalResult{}, http.StatusServiceUnavailable, errors.New("series additions are unavailable")
	}
	enabled, err := w.approvals.DefaultSeriesAddsEnabled(ctx, w.seriesEndpointRef)
	if err != nil {
		return seriesProposalResult{}, http.StatusServiceUnavailable, errors.New("could not check series additions")
	}
	if !enabled {
		return seriesProposalResult{}, http.StatusConflict, errSeriesPaused
	}
	id, err := w.resolveHouseholdSeries(ctx, title, year)
	if err != nil {
		return seriesProposalResult{}, http.StatusConflict, err
	}
	input, err := w.defaultSeriesAddInput(ctx, id)
	if err != nil {
		return seriesProposalResult{}, http.StatusConflict, err
	}
	return w.createSeriesProposalFor(ctx, input, true, actor, &householdSeriesSelection{title: title, year: year})
}

func (w *Web) createSeriesProposal(req *http.Request, input seriesAddInput, live bool) (seriesProposalResult, int, error) {
	actor := w.adminSeriesActor(req)
	return w.createSeriesProposalFor(req.Context(), input, live, actor, nil)
}

func (w *Web) createSeriesProposalFor(ctx context.Context, input seriesAddInput, live bool, actor seriesProposalActor, selection *householdSeriesSelection) (seriesProposalResult, int, error) {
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
	preview, draft, err := w.buildSeriesAddPreview(ctx, input)
	if err != nil {
		if errors.Is(err, errSeriesAlreadyManaged) {
			return seriesProposalResult{}, http.StatusConflict, errSeriesAlreadyManaged
		}
		return fail(http.StatusBadGateway, "could not prepare series proposal")
	}
	if selection != nil && (!strings.EqualFold(preview.Title, selection.title) || preview.Year != selection.year) {
		return fail(http.StatusConflict, "series selection changed; search again")
	}
	if draft == nil {
		return fail(http.StatusUnprocessableEntity, "Sonarr version is not supported for series proposals")
	}
	if live {
		if !draft.ValidForInitialAdd() {
			return fail(http.StatusUnprocessableEntity, "series settings are not supported for a live add")
		}
		if err := w.checkSeriesStorage(ctx, draft); err != nil {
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
	var result seriesProposalResult
	if actor.sessionRef == "" || actor.withValid == nil {
		return fail(http.StatusUnauthorized, "sign in required")
	}
	err = actor.withValid(func(check func() (time.Time, bool)) error {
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
			PreviewJSON: string(raw), CreatorSessionRef: actor.sessionRef, State: approval.Proposed,
			CreatedAt: created, ExpiresAt: created.Add(5 * time.Minute),
		}
		var err error
		if live {
			err = w.approvals.CreateLiveSeriesProposalChecked(ctx, proposal, check)
		} else {
			err = w.approvals.CreateProposalChecked(ctx, proposal, check)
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
	var input struct {
		ProposalID string `json:"proposal_id"`
		Requester  string `json:"requester"`
	}
	if !decodeBody(out, req, &input) {
		return
	}
	w.decideSeriesAdd(out, req.Context(), w.adminSeriesActor(req), req.URL.Path, input.ProposalID, input.Requester)
}

func (w *Web) handleHouseholdSeriesConfirm(out http.ResponseWriter, req *http.Request, auth *familyAuth, token string) {
	var input struct {
		ProposalID string `json:"proposal_id"`
	}
	if !decodeBody(out, req, &input) {
		return
	}
	actor, err := auth.seriesActor(token)
	if err != nil {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	principal, label, err := auth.seriesRequester(req.Context(), token)
	if err != nil || actor.household == nil || *actor.household != principal {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	actor.requester = label
	w.decideSeriesAdd(out, req.Context(), actor, "/api/series-add/live-confirm-add", input.ProposalID, "")
}

func (w *Web) decideSeriesAdd(out http.ResponseWriter, ctx context.Context, actor seriesProposalActor, operation, proposalID, requester string) {
	if w.approvals == nil {
		writeJSON(out, http.StatusServiceUnavailable, map[string]string{"error": "proposal storage unavailable"})
		return
	}
	if proposalID == "" || len(proposalID) > 128 {
		writeJSON(out, http.StatusBadRequest, map[string]string{"error": "invalid series proposal"})
		return
	}
	if actor.household != nil && (operation != "/api/series-add/live-confirm-add" || requester != "" || actor.requester == "") {
		writeJSON(out, http.StatusForbidden, map[string]string{"error": "request not allowed"})
		return
	}
	sessionRef := actor.sessionRef
	proposal, err := w.approvals.GetProposal(ctx, proposalID)
	live := strings.HasPrefix(operation, "/api/series-add/live-")
	expectedAction := store.SonarrSeriesAddAction
	if live {
		expectedAction = store.SonarrSeriesAddLiveAction
	}
	if errors.Is(err, store.ErrProposalNotFound) || (err == nil && (proposal.Action != expectedAction || proposal.CreatorSessionRef != sessionRef)) {
		seriesActorReply(out, actor, http.StatusNotFound, map[string]string{"error": "series proposal not found"})
		return
	}
	if err != nil {
		seriesActorReply(out, actor, http.StatusServiceUnavailable, map[string]string{"error": "series proposal storage unavailable"})
		return
	}
	// A household request rejected before dispatch has sent nothing, so say so plainly.
	rejected := func(status int, adminMessage, householdMessage string) {
		data := map[string]string{"error": adminMessage}
		if actor.household != nil && proposal.State == approval.Proposed {
			data = map[string]string{"error": householdMessage, "code": "not_added"}
		}
		seriesActorReply(out, actor, status, data)
	}
	const changed = "Something changed, so nothing was added. Ask to add it again."
	const unreachable = "Marmalade couldn't check with the media server, so nothing was added. Try again in a few minutes."
	if actor.household != nil && (proposal.State == approval.Proposed || proposal.State == approval.Expired) {
		message := ""
		if enabled, err := w.approvals.DefaultSeriesAddsEnabled(ctx, w.seriesEndpointRef); err == nil && !enabled {
			message = "Series additions are paused, so nothing was added. Ask the owner for help."
		} else if proposal.State == approval.Expired || !time.Now().Before(proposal.ExpiresAt) {
			message = "That request expired, so nothing was added. Ask to add it again."
		}
		if message != "" {
			seriesActorReply(out, actor, http.StatusConflict, map[string]string{"error": message, "code": "not_added"})
			return
		}
	}
	// Validate before changing state so a missing choice can simply be retried.
	requesterTag := ""
	sends := operation == "/api/series-add/live-dispatch" || operation == "/api/series-add/live-confirm-add"
	if actor.household != nil {
		requesterTag = actor.requester
	} else if sends && w.household.Configured() {
		var known bool
		if requesterTag, known = w.household.TagLabel(requester); !known {
			seriesActorReply(out, actor, http.StatusBadRequest, map[string]string{"error": "Choose who is asking before adding.", "code": "requester_required"})
			return
		}
	} else if requester != "" {
		seriesActorReply(out, actor, http.StatusBadRequest, map[string]string{"error": "invalid series proposal"})
		return
	}
	to, outcome := approval.Cancelled, "cancelled"
	evidence := approval.Evidence{}
	var draft *sonarr.SeriesAddRequest
	var endpointRef string
	var auditBeforeCheck int64
	if operation == "/api/series-add/confirm" || operation == "/api/series-add/live-approve" ||
		operation == "/api/series-add/live-dispatch" || operation == "/api/series-add/live-confirm-add" {
		var snapshot seriesAddSnapshot
		if json.Unmarshal([]byte(proposal.PreviewJSON), &snapshot) != nil || !snapshot.Input.valid() ||
			proposal.TargetRef != fmt.Sprintf("sonarr:tvdb:%d", snapshot.Input.TVDBID) {
			seriesActorReply(out, actor, http.StatusConflict, map[string]string{"error": "series proposal is invalid"})
			return
		}
		if live {
			endpointRef, err = w.liveSeriesEndpoint()
			if err != nil || endpointRef != snapshot.EndpointRef ||
				(!w.defaultSeriesAdds && (snapshot.Input.TVDBID != w.liveSeriesTVDBID || *snapshot.Input.SearchMissing)) {
				rejected(http.StatusConflict, "live series authorization changed; prepare a new proposal", changed)
				return
			}
		}
		if operation == "/api/series-add/live-confirm-add" {
			defaults, defaultsErr := w.defaultSeriesAddInput(ctx, snapshot.Input.TVDBID)
			if defaultsErr != nil || !reflect.DeepEqual(defaults, snapshot.Input) {
				rejected(http.StatusConflict, "series defaults changed or are unavailable; ask to add the series again", unreachable)
				return
			}
		}
		if w.defaultSeriesAdds && (operation == "/api/series-add/live-confirm-add" || operation == "/api/series-add/live-dispatch") {
			auditBeforeCheck, err = w.approvals.SeriesAddAuditWatermark(ctx)
			if err != nil {
				rejected(http.StatusServiceUnavailable, "could not check previous series additions", unreachable)
				return
			}
		}
		var preview seriesAddPreview
		preview, draft, err = w.buildSeriesAddPreview(ctx, snapshot.Input)
		if errors.Is(err, errSeriesAlreadyManaged) {
			seriesActorReply(out, actor, http.StatusConflict, map[string]string{"error": "This series is already in Sonarr.", "code": "series_already_exists"})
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
			message := changed
			if err != nil {
				message = unreachable
			}
			rejected(http.StatusConflict, "series preview changed or is unavailable; prepare a new plan", message)
			return
		}
		to, outcome = approval.Approved, "approved"
		evidence = approval.Evidence{AdminSessionValid: true, ExactPreview: true}
	}
	if operation == "/api/series-add/live-dispatch" {
		w.dispatchLiveSeriesAdd(out, ctx, actor, proposal, endpointRef, draft, auditBeforeCheck, requesterTag)
		return
	}
	err = actor.withValid(func(check func() (time.Time, bool)) error {
		now, valid := check()
		if !valid {
			return errSessionInvalid
		}
		if err := w.approvals.TransitionProposalChecked(ctx, proposal.ID, "", to, sessionRef, outcome, evidence, now, check); err != nil {
			return err
		}
		if operation != "/api/series-add/live-confirm-add" {
			writeJSON(out, http.StatusOK, map[string]string{"status": outcome})
		}
		return nil
	})
	if errors.Is(err, errSessionInvalid) || errors.Is(err, store.ErrApprovalSessionExpired) {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
	} else if err != nil {
		rejected(http.StatusConflict, "series proposal could not be changed", changed)
	} else if operation == "/api/series-add/live-confirm-add" {
		w.dispatchLiveSeriesAdd(out, ctx, actor, proposal, endpointRef, draft, auditBeforeCheck, requesterTag)
	}
}

func (w *Web) checkSeriesStorage(ctx context.Context, draft *sonarr.SeriesAddRequest) error {
	if w.quota != nil {
		return addgate.CheckQuota(ctx, w.quota, w.minFreePercent)
	}
	return addgate.CheckStorage(ctx, w.sonarr, draft.RootFolderPath, w.minFreePercent)
}

func (w *Web) dispatchLiveSeriesAdd(out http.ResponseWriter, ctx context.Context, actor seriesProposalActor, proposal store.ApprovalProposal,
	endpointRef string, draft *sonarr.SeriesAddRequest, auditBeforeCheck int64, requesterTag string) {
	notAdded := func(message string) {
		seriesActorReply(out, actor, http.StatusConflict, map[string]string{"error": message, "code": "not_added"})
	}
	// Both checks precede the durable claim so a failure cannot leave a blocking attempt.
	if err := w.checkSeriesStorage(ctx, draft); err != nil {
		notAdded(err.Error())
		return
	}
	tagged := *draft
	if requesterTag != "" {
		if actor.household != nil {
			enabled, err := w.approvals.DefaultSeriesAddsEnabled(ctx, endpointRef)
			if err != nil {
				notAdded("Could not check whether additions are enabled. Ask the owner for help.")
				return
			}
			if !enabled {
				notAdded("Series additions are paused. Ask the owner for help.")
				return
			}
		}
		err := actor.withValid(func(check func() (time.Time, bool)) error {
			if _, valid := check(); !valid {
				return errSessionInvalid
			}
			return nil
		})
		if err != nil {
			writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
			return
		}
		tagID, err := w.sonarr.EnsureTag(ctx, requesterTag)
		if err != nil {
			notAdded("Could not tag the series for the person asking, so nothing was added. Ask to add it again.")
			return
		}
		tagged.Tags = []int{tagID}
	}
	attemptID, err := randomToken()
	if err != nil {
		seriesActorReply(out, actor, http.StatusInternalServerError, map[string]string{"error": "could not prepare dispatch"})
		return
	}
	evidence := approval.Evidence{
		AdminSessionValid: true, ExactPreview: true, DispatchChecksComplete: true,
		LiveActionsEnabled: true, AllowlistVerified: true, ActorAuthorized: true,
		RateLimitAvailable: true, AuditAvailable: true,
	}
	err = actor.withValid(func(check func() (time.Time, bool)) error {
		if _, valid := check(); !valid {
			return errSessionInvalid
		}
		if w.defaultSeriesAdds {
			if actor.household != nil {
				return w.approvals.ClaimDefaultHouseholdSeriesAdd(ctx, proposal.ID, attemptID, actor.sessionRef, endpointRef, evidence, check, auditBeforeCheck, requesterTag, *actor.household)
			}
			return w.approvals.ClaimDefaultSeriesAdd(ctx, proposal.ID, attemptID, actor.sessionRef, endpointRef, evidence, check, auditBeforeCheck, requesterTag)
		}
		if actor.household != nil {
			return errSessionInvalid
		}
		return w.approvals.ClaimSeriesAdd(ctx, proposal.ID, attemptID, actor.sessionRef, endpointRef, evidence, check, requesterTag)
	})
	if errors.Is(err, errSessionInvalid) || errors.Is(err, store.ErrApprovalSessionExpired) {
		writeJSON(out, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	if err != nil {
		data := map[string]string{"error": "series dispatch was not authorized, was already attempted, or another dispatch needs review. If this keeps happening, ask the owner to run: marmalade additions"}
		if actor.household != nil {
			// The claim failed, so this request sent nothing to Sonarr.
			data = map[string]string{"error": "Nothing was sent this time. The owner may need to check an earlier request first.", "code": "not_added"}
		}
		seriesActorReply(out, actor, http.StatusConflict, data)
		return
	}
	_, sendErr := w.sonarr.AddSeries(ctx, tagged)
	state, outcome := approval.Accepted, "accepted"
	resultEvidence := approval.Evidence{VerifiedAcceptance: true}
	if sendErr != nil {
		state, outcome = approval.Unknown, "unknown"
		resultEvidence = approval.Evidence{AmbiguousResponse: true}
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := w.approvals.TransitionProposal(recordCtx, proposal.ID, attemptID, state, actor.sessionRef, outcome, resultEvidence, time.Now()); err != nil {
		seriesActorReply(out, actor, http.StatusInternalServerError, map[string]string{"error": "dispatch outcome could not be recorded; check Sonarr and do not retry", "code": "unknown"})
		return
	}
	seriesActorReply(out, actor, http.StatusOK, map[string]string{"status": outcome})
}
