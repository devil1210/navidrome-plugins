package webui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"jams-bot/internal/queue"
)

func TestWebUIEndpoints(t *testing.T) {
	store, err := queue.NewStore(filepath.Join(t.TempDir(), ".download_queue.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(store)

	// GET /
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<!DOCTYPE html>") {
		t.Fatalf("unexpected GET / response: code=%d", rec.Code)
	}

	// GET /api/queue
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/queue", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected GET /api/queue code=%d", rec.Code)
	}
	var snap queue.Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Paused {
		t.Fatalf("expected paused=false initially")
	}

	// POST /api/pause & /api/resume
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/pause", bytes.NewReader([]byte("{}"))))
	if rec.Code != http.StatusOK {
		t.Fatalf("pause failed: %d", rec.Code)
	}
	if !store.Snapshot().Paused {
		t.Fatalf("expected paused=true after /api/pause")
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/resume", bytes.NewReader([]byte("{}"))))
	if rec.Code != http.StatusOK || store.Snapshot().Paused {
		t.Fatalf("resume failed")
	}
}
