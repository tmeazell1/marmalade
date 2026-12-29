package chat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type historyTestSession struct{}

func (historyTestSession) AskWithTrace(context.Context, tools.Role, string) (string, []agent.ToolTrace, error) {
	return "answer", []agent.ToolTrace{{Name: "get_service_health", Status: "completed"}}, nil
}

func (historyTestSession) Reset(context.Context) error { return nil }

type historyTestStore struct {
	saveErr, purgeErr error
	saved             bool
}

func (s *historyTestStore) SaveExchange(ctx context.Context, _, _, _, _ string, _ time.Time) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.saved = true
	return s.saveErr
}

func (s *historyTestStore) PurgeHistory(context.Context, time.Time, int) error { return s.purgeErr }

func TestHistoryPersistenceFailuresAreVisibleAndPrivate(t *testing.T) {
	for _, stage := range []string{"save", "purge"} {
		t.Run(stage, func(t *testing.T) {
			store := &historyTestStore{}
			if stage == "save" {
				store.saveErr = errors.New("private-title fake-secret /private-path")
			} else {
				store.purgeErr = errors.New("private-title fake-secret /private-path")
			}
			var logs strings.Builder
			recorder := &Recorder{Session: historyTestSession{}, store: store, redact: func(s string) string { return s }, days: 1, log: &logs}
			answer, traces, err := recorder.AskWithTrace(context.Background(), tools.Admin, "question")
			if err == nil || answer != "answer" || len(traces) != 1 || !store.saved {
				t.Fatalf("persistence failure appeared successful: %q %+v %v", answer, traces, err)
			}
			for _, private := range []string{"private-title", "fake-secret", "/private-path"} {
				if strings.Contains(err.Error()+logs.String(), private) {
					t.Fatalf("persistence failure leaked %q", private)
				}
			}
		})
	}
}

func TestHistoryFailureKeepsAnswerWithVisibleError(t *testing.T) {
	recorder := &Recorder{
		Session: historyTestSession{}, store: &historyTestStore{saveErr: errors.New("private-path")},
		redact: func(s string) string { return s }, days: 1, log: &strings.Builder{},
	}
	var output strings.Builder
	if err := CLI(context.Background(), recorder, strings.NewReader("question\n/quit\n"), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Marmalade: answer") || !strings.Contains(output.String(), "Error: could not persist chat history") {
		t.Fatalf("CLI hid the answer or persistence failure: %s", output.String())
	}
	web := &Web{session: recorder}
	response := httptest.NewRecorder()
	web.handleChat(response, httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"message":"question"}`)))
	var body struct {
		Answer string `json:"answer"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusBadGateway || body.Answer != "answer" || !strings.Contains(body.Error, "could not persist chat history") {
		t.Fatalf("web hid the answer or persistence failure: %d %+v", response.Code, body)
	}
}

func TestHistorySaveSurvivesClientDisconnect(t *testing.T) {
	store := &historyTestStore{}
	recorder := &Recorder{Session: historyTestSession{}, store: store, redact: func(s string) string { return s }, days: 1, log: &strings.Builder{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	answer, _, err := recorder.AskWithTrace(ctx, tools.Admin, "question")
	if err != nil || answer != "answer" || !store.saved {
		t.Fatalf("disconnected exchange was not persisted: %q %v", answer, err)
	}
}
