package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// PlaylistEntry stores last processed hash and timestamp for a Navidrome playlist ID.
type PlaylistEntry struct {
	CommentHash   string  `json:"comment_hash"`
	Changed       *string `json:"changed"`
	LastProcessed string  `json:"last_processed"`
}

// Settings mirrors __settings__ in .state.json.
type Settings struct {
	MaxAlbumsPerSync       int `json:"max_albums_per_sync"`
	MaxAlbumsPerIncomplete int `json:"max_albums_per_incomplete"`
}

// IgnoredItem mirrors entries inside __ignored__.
type IgnoredItem struct {
	Name       string `json:"name"`
	Artist     string `json:"artist"`
	NormName   string `json:"norm_name"`
	NormArtist string `json:"norm_artist"`
	AddedAt    string `json:"added_at"`
}

// FailedItem mirrors entries inside __failed_items__.
type FailedItem struct {
	Name         string `json:"name"`
	Artist       string `json:"artist"`
	NormName     string `json:"norm_name"`
	NormArtist   string `json:"norm_artist"`
	URL          string `json:"url"`
	FailureCount int    `json:"failure_count"`
	LastReason   string `json:"last_reason"`
	FirstAttempt string `json:"first_attempt"`
	LastAttempt  string `json:"last_attempt"`
	IsPermanent  bool   `json:"is_permanent"`
}

// Store manages .state.json while preserving all unknown top-level keys verbatim.
type Store struct {
	mu       sync.RWMutex
	filePath string
	raw      map[string]json.RawMessage
}

// NewStore loads .state.json (or initializes an empty state map if missing).
func NewStore(filePath string) (*Store, error) {
	s := &Store{
		filePath: filePath,
		raw:      make(map[string]json.RawMessage),
	}
	if err := s.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

// Load reads .state.json from disk.
func (s *Store) Load() error {
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		return err
	}
	m := make(map[string]json.RawMessage)
	if len(data) > 0 {
		if err := json.Unmarshal(data, &m); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.raw = m
	s.mu.Unlock()
	return nil
}

func (s *Store) saveLocked() error {
	if s.filePath == "" {
		return nil
	}
	data, err := json.MarshalIndent(s.raw, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.filePath), 0o775); err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o664)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

// HashText returns the lowercase SHA-256 hex digest of text.
func HashText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// IsAlreadyProcessed checks if playlistID already processed the same missingText hash.
func (s *Store) IsAlreadyProcessed(playlistID, missingText string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rawEntry, ok := s.raw[playlistID]
	if !ok {
		return false
	}
	var entry PlaylistEntry
	if err := json.Unmarshal(rawEntry, &entry); err != nil {
		return false
	}
	return entry.CommentHash == HashText(missingText)
}

// MarkProcessed records the missingText hash for playlistID and persists atomically.
func (s *Store) MarkProcessed(playlistID, missingText string, changed *string) error {
	entry := PlaylistEntry{
		CommentHash:   HashText(missingText),
		Changed:       changed,
		LastProcessed: time.Now().UTC().Format(time.RFC3339),
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.raw[playlistID] = b
	return s.saveLocked()
}

// GetSettings returns __settings__ with defaults applied.
func (s *Store) GetSettings() Settings {
	cfg := Settings{
		MaxAlbumsPerSync:       20,
		MaxAlbumsPerIncomplete: 15,
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if rawCfg, ok := s.raw["__settings__"]; ok {
		_ = json.Unmarshal(rawCfg, &cfg)
	}
	if cfg.MaxAlbumsPerSync <= 0 {
		cfg.MaxAlbumsPerSync = 20
	}
	if cfg.MaxAlbumsPerIncomplete <= 0 {
		cfg.MaxAlbumsPerIncomplete = 15
	}
	return cfg
}

// IsIgnored checks whether name (and optional artist) is present in __ignored__.
func (s *Store) IsIgnored(name, artist string) bool {
	if name == "" {
		return false
	}
	normName := NormalizeIgnoreStr(name)
	normArtist := NormalizeIgnoreStr(artist)

	s.mu.RLock()
	defer s.mu.RUnlock()
	rawIgnored, ok := s.raw["__ignored__"]
	if !ok {
		return false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(rawIgnored, &items); err != nil {
		return false
	}
	for _, it := range items {
		var strItem string
		if json.Unmarshal(it, &strItem) == nil {
			if NormalizeIgnoreStr(strItem) == normName {
				return true
			}
			continue
		}
		var obj IgnoredItem
		if json.Unmarshal(it, &obj) == nil {
			if obj.NormName == normName && (obj.NormArtist == "" || normArtist == "" || obj.NormArtist == normArtist) {
				return true
			}
		}
	}
	return false
}

// IsAuditedCompleted checks if artist + album exists in __audited_completed__.
func (s *Store) IsAuditedCompleted(albumName, artistName string) bool {
	key := NormalizeIgnoreStr(artistName) + " - " + NormalizeIgnoreStr(albumName)
	if strings.TrimSpace(key) == "-" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rawMap, ok := s.raw["__audited_completed__"]
	if !ok {
		return false
	}
	var m map[string]string
	if err := json.Unmarshal(rawMap, &m); err != nil {
		return false
	}
	_, exists := m[key]
	return exists
}

// MarkAuditedCompleted records an album as audited-complete and persists atomically.
func (s *Store) MarkAuditedCompleted(albumName, artistName string) error {
	key := NormalizeIgnoreStr(artistName) + " - " + NormalizeIgnoreStr(albumName)
	s.mu.Lock()
	defer s.mu.Unlock()
	m := make(map[string]string)
	if rawMap, ok := s.raw["__audited_completed__"]; ok {
		_ = json.Unmarshal(rawMap, &m)
	}
	m[key] = time.Now().UTC().Format(time.RFC3339)
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	s.raw["__audited_completed__"] = b
	return s.saveLocked()
}
