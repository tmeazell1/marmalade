package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestServiceErrorsAreExplicitAndRedacted(t *testing.T) {
	registry := testRegistry(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, "fake-sonarr-key")
	})
	_, err := registry.Execute(context.Background(), Admin, "get_service_health", json.RawMessage(`{"service":"sonarr"}`))
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "fake-sonarr-key") {
		t.Fatalf("unexpected service error: %v", err)
	}
}
