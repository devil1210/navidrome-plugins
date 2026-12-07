package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestStatePreservesUnknownKeysAndNormalizes(t *testing.T) {
	if got := NormalizeIgnoreStr("Café_del_Mar (2024)!"); got != "cafe del mar 2024" {
		t.Fatalf("unexpected normalize result: %q", got)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, ".state.json")
	seed := `{
  "__picard_plugins__": {"auto_romanizer": true},
  "__ignored__": [{"name": "Test Song", "artist": "Test Artist", "norm_name": "test song", "norm_artist": "test artist", "added_at": "2026-01-01"}],
  "__settings__": {"max_albums_per_sync": 12, "max_albums_per_incomplete": 8}
}`
	if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if !s.IsIgnored("Test Song!", "Test Artist") {
		t.Fatalf("expected Test Song to be ignored")
	}
	if cfg := s.GetSettings(); cfg.MaxAlbumsPerSync != 12 {
		t.Fatalf("expected MaxAlbumsPerSync=12, got %d", cfg.MaxAlbumsPerSync)
	}
	if err := s.MarkProcessed("pl-1", "track A by B", nil); err != nil {
		t.Fatal(err)
	}
	if !s.IsAlreadyProcessed("pl-1", "track A by B") {
		t.Fatalf("expected pl-1 to be marked processed")
	}

	// Verify unknown __picard_plugins__ key was preserved verbatim
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["__picard_plugins__"]; !ok {
		t.Fatalf("unknown key __picard_plugins__ was dropped")
	}
}
