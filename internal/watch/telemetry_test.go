package watch

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tmeazell1/marmalade/internal/obs"
)

func TestTraceFailureDegradesHealth(t *testing.T) {
	runner := &Runner{
		Interval: time.Minute, lastRun: time.Now(), lastStatus: obs.Complete,
		TelemetryError: func() error { return errors.New("private output error") },
	}
	response := httptest.NewRecorder()
	runner.Health(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "telemetry_failing") {
		t.Fatalf("trace failure did not degrade health: %d %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "private") {
		t.Fatal("health exposed the underlying error")
	}
}
