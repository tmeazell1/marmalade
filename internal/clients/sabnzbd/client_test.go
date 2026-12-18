package sabnzbd

import (
	"encoding/json"
	"testing"
)

func TestMissingTotalIsRejected(t *testing.T) {
	var queue Queue
	if err := json.Unmarshal([]byte(`{"slots":[]}`), &queue); err == nil {
		t.Fatal("queue without total was accepted")
	}
	var history History
	if err := json.Unmarshal([]byte(`{"slots":[]}`), &history); err == nil {
		t.Fatal("history without total was accepted")
	}
	if err := json.Unmarshal([]byte(`{"slots":[],"noofslots_total":0}`), &queue); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"slots":[],"noofslots":0}`), &history); err != nil {
		t.Fatal(err)
	}
}
