package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tmeazell1/marmalade/internal/addgate"
	"github.com/tmeazell1/marmalade/internal/approval"
	"github.com/tmeazell1/marmalade/internal/clients/sonarr"
)

const lowDisk = `[{"path":"/private","freeSpace":20,"totalSpace":1000}]`

// taggingWrites emulates Sonarr's tag and series POSTs and records the sent tags.
func taggingWrites(fixture *seriesPreviewFixture, sent *[]int, order *[]string) {
	fixture.writeHook = func(w http.ResponseWriter, req *http.Request) {
		*order = append(*order, req.URL.Path)
		if req.URL.Path == "/api/v3/tag" {
			var tag struct {
				Label string `json:"label"`
			}
			if json.NewDecoder(req.Body).Decode(&tag) != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			fixture.mu.Lock()
			fixture.tags = fmt.Sprintf(`[{"id":7,"label":%q}]`, tag.Label)
			fixture.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"id":7,"label":%q}`, tag.Label)
			return
		}
		var draft sonarr.SeriesAddRequest
		if json.NewDecoder(req.Body).Decode(&draft) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		*sent = draft.Tags
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 42, "title": draft.Title, "tvdbId": draft.TVDBID,
			"qualityProfileId": draft.QualityProfileID, "rootFolderPath": draft.RootFolderPath,
			"seriesType": draft.SeriesType, "seasonFolder": draft.SeasonFolder,
			"monitored": draft.Monitored, "monitorNewItems": draft.MonitorNewItems, "tags": draft.Tags,
		})
	}
}

func TestChatSeriesLowStorageBlocksWithoutAConfirmation(t *testing.T) {
	web, fixture, _ := chatSeriesFixture(t)
	fixture.disk = lowDisk
	rec := post(web, "/api/chat", `{"message":"add Fixture Series"}`, signIn(t, web))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "2.0% free") ||
		strings.Contains(rec.Body.String(), `"confirmation"`) || strings.Contains(rec.Body.String(), "/private") ||
		fixture.writes.Load() != 0 {
		t.Fatalf("low storage not reported: %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatSeriesStorageIsRecheckedAtConfirmation(t *testing.T) {
	web, fixture, _ := chatSeriesFixture(t)
	household, err := addgate.NewHousehold([]string{"Alex"})
	if err != nil {
		t.Fatal(err)
	}
	web = web.WithSeriesAddPolicy(0, household)
	cookie := signIn(t, web)
	id := requestChatSeries(t, web, cookie)
	fixture.mu.Lock()
	fixture.disk = lowDisk
	fixture.mu.Unlock()
	rec := post(web, "/api/series-add/live-confirm-add", `{"proposal_id":"`+id+`","requester":"Alex"}`, cookie)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"not_added"`) ||
		!strings.Contains(rec.Body.String(), "2.0% free") || fixture.writes.Load() != 0 {
		t.Fatalf("low storage allowed a write: %d %s writes=%d", rec.Code, rec.Body.String(), fixture.writes.Load())
	}
	assertNoDispatchClaim(t, web, id)
}

type fakeQuota struct{ free atomic.Int64 }

func (q *fakeQuota) Quota(context.Context) (int64, int64, error) { return q.free.Load(), 1000, nil }

func TestChatSeriesQuotaOverridesSonarrDisks(t *testing.T) {
	web, fixture, model := chatSeriesFixture(t)
	quota := &fakeQuota{}
	quota.free.Store(20)
	web = web.WithStorageQuota(quota)
	cookie := signIn(t, web)
	rec := post(web, "/api/chat", `{"message":"add Fixture Series"}`, cookie)
	if !strings.Contains(rec.Body.String(), "2.0% free") || strings.Contains(rec.Body.String(), `"confirmation"`) {
		t.Fatalf("quota did not block while Sonarr showed space: %s", rec.Body.String())
	}
	quota.free.Store(500)
	fixture.disk = `[]`
	model.round = 0
	id := requestChatSeries(t, web, cookie)
	quota.free.Store(20)
	rec = post(web, "/api/series-add/live-confirm-add", `{"proposal_id":"`+id+`"}`, cookie)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not_added") || fixture.writes.Load() != 0 {
		t.Fatalf("quota drop allowed a write: %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatSeriesRequesterIsTaggedAndAudited(t *testing.T) {
	web, fixture, model := chatSeriesFixture(t)
	household, err := addgate.NewHousehold([]string{"Alex", "Mary Jo"})
	if err != nil {
		t.Fatal(err)
	}
	web = web.WithSeriesAddPolicy(0, household)
	var sent []int
	var order []string
	taggingWrites(fixture, &sent, &order)
	cookie := signIn(t, web)

	chat := post(web, "/api/chat", `{"message":"add Fixture Series"}`, cookie)
	var response struct {
		Confirmation struct {
			ID         string   `json:"proposal_id"`
			Requesters []string `json:"requesters"`
		} `json:"confirmation"`
	}
	if json.Unmarshal(chat.Body.Bytes(), &response) != nil || response.Confirmation.ID == "" ||
		strings.Join(response.Confirmation.Requesters, ",") != "Alex,Mary Jo" {
		t.Fatalf("missing requester choices: %s", chat.Body.String())
	}
	id := response.Confirmation.ID
	for _, body := range []string{
		`{"proposal_id":"` + id + `"}`,
		`{"proposal_id":"` + id + `","requester":"Mallory"}`,
	} {
		rec := post(web, "/api/series-add/live-confirm-add", body, cookie)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "requester_required") || fixture.writes.Load() != 0 {
			t.Fatalf("unlisted requester accepted: %d %s", rec.Code, rec.Body.String())
		}
	}
	confirm := `{"proposal_id":"` + id + `","requester":"Mary Jo"}`
	rec := post(web, "/api/series-add/live-confirm-add", confirm, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"accepted"`) ||
		len(sent) != 1 || sent[0] != 7 || strings.Join(order, " ") != "/api/v3/tag /api/v3/series" {
		t.Fatalf("tagged add failed: %d %s sent=%v order=%v", rec.Code, rec.Body.String(), sent, order)
	}
	events, err := web.approvals.ApprovalAuditEvents(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	recorded := ""
	for _, event := range events {
		recorded += event.Requester
	}
	if recorded != "added-by-mary-jo" {
		t.Fatalf("requester not audited: %q", recorded)
	}
	if rec := post(web, "/api/series-add/live-confirm-add", confirm, cookie); rec.Code != http.StatusConflict || fixture.writes.Load() != 2 {
		t.Fatalf("replay changed something: %d", rec.Code)
	}

	// A second add by the same person reuses the existing tag.
	model.round = 0
	second := post(web, "/api/chat", `{"message":"add Fixture Series"}`, cookie)
	if json.Unmarshal(second.Body.Bytes(), &response) != nil {
		t.Fatal("invalid second confirmation")
	}
	rec = post(web, "/api/series-add/live-confirm-add", `{"proposal_id":"`+response.Confirmation.ID+`","requester":"Mary Jo"}`, cookie)
	if rec.Code != http.StatusOK || fixture.writes.Load() != 3 {
		t.Fatalf("tag was not reused: %d %s writes=%d", rec.Code, rec.Body.String(), fixture.writes.Load())
	}
}

func TestChatSeriesTagFailureSendsNoAddAndLeavesNoBarrier(t *testing.T) {
	web, fixture, model := chatSeriesFixture(t)
	household, err := addgate.NewHousehold([]string{"Alex"})
	if err != nil {
		t.Fatal(err)
	}
	web = web.WithSeriesAddPolicy(0, household)
	fixture.writeHook = func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/v3/tag" {
			t.Error("series add sent after the tag failed")
		}
		http.Error(w, "failed", http.StatusInternalServerError)
	}
	cookie := signIn(t, web)
	id := requestChatSeries(t, web, cookie)
	rec := post(web, "/api/series-add/live-confirm-add", `{"proposal_id":"`+id+`","requester":"Alex"}`, cookie)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"not_added"`) || fixture.writes.Load() != 1 {
		t.Fatalf("tag failure not handled: %d %s", rec.Code, rec.Body.String())
	}
	assertNoDispatchClaim(t, web, id)

	var sent []int
	var order []string
	fixture.mu.Lock()
	taggingWrites(fixture, &sent, &order)
	fixture.mu.Unlock()
	model.round = 0
	id = requestChatSeries(t, web, cookie)
	rec = post(web, "/api/series-add/live-confirm-add", `{"proposal_id":"`+id+`","requester":"Alex"}`, cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"accepted"`) {
		t.Fatalf("later add was blocked: %d %s", rec.Code, rec.Body.String())
	}
}

func assertNoDispatchClaim(t *testing.T, web *Web, id string) {
	t.Helper()
	proposal, err := web.approvals.GetProposal(context.Background(), id)
	if err != nil || proposal.State != approval.Approved {
		t.Fatalf("a dispatch was claimed: %v %v", proposal.State, err)
	}
}
