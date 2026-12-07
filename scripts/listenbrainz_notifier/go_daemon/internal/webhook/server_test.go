package webhook

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestWebhookHealthCookiesAndAdd(t *testing.T) {
	tmp := t.TempDir()
	cookiesDir := filepath.Join(tmp, "cookies")
	discPath := filepath.Join(tmp, "discovery_cookies.txt")

	var mu sync.Mutex
	var gotCmd string
	h := NewHandler(Options{
		CookiesDir:           cookiesDir,
		DiscoveryCookiesPath: discPath,
		DefaultChatID:        "133994080",
		OnCommand: func(cmd, chatID string, _ any) {
			mu.Lock()
			gotCmd = cmd
			mu.Unlock()
		},
	})

	// Health check
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("missing CORS header")
	}

	// Save cookies (both)
	payload := `{"target":"both","cookies_txt":"# Netscape HTTP Cookie File\n.youtube.com\tTRUE\t/\tTRUE\t0\tSAPISID\tabc"}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/cookies", bytes.NewBufferString(payload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/cookies, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(cookiesDir, "burner_alie.txt")); err != nil {
		t.Fatalf("burner_alie.txt not written: %v", err)
	}
	if _, err := os.Stat(discPath); err != nil {
		t.Fatalf("discovery_cookies.txt not written: %v", err)
	}

	// List cookies
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cookies", nil))
	var listResp struct {
		OK    bool     `json:"ok"`
		Files []string `json:"files"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Files) != 1 || listResp.Files[0] != "burner_alie.txt" {
		t.Fatalf("unexpected cookies list: %+v", listResp)
	}

	// /api/add
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/add", bytes.NewBufferString(`{"url":"https://music.youtube.com/playlist?list=123"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/add, got %d", rec.Code)
	}
	_ = gotCmd
}
