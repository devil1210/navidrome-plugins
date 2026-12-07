package enricher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// TrackMeta holds cached ListenBrainz track metadata.
type TrackMeta struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Album  string `json:"album,omitempty"`
}

// Client queries ListenBrainz APIs and caches results in .lbz_cache.json.
type Client struct {
	mu         sync.RWMutex
	baseURL    string
	username   string
	token      string
	cacheFile  string
	httpClient *http.Client
	titleMap   map[string]TrackMeta
}

// NewClient initializes a ListenBrainz enricher backed by cacheFile.
func NewClient(username, token, cacheFile string) (*Client, error) {
	c := &Client{
		baseURL:    "https://api.listenbrainz.org",
		username:   strings.TrimSpace(username),
		token:      strings.TrimSpace(token),
		cacheFile:  cacheFile,
		httpClient: &http.Client{Timeout: 20 * time.Second},
		titleMap:   make(map[string]TrackMeta),
	}
	if cacheFile != "" {
		data, err := os.ReadFile(cacheFile)
		if err == nil && len(data) > 0 {
			_ = json.Unmarshal(data, &c.titleMap)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return c, nil
}

func normalizeTitle(s string) string {
	s = strings.ReplaceAll(s, "’", "'")
	s = strings.ReplaceAll(s, "`", "'")
	s = strings.ReplaceAll(s, "“", `"`)
	s = strings.ReplaceAll(s, "”", `"`)
	return strings.TrimSpace(strings.ToLower(s))
}

// LookupTitle returns cached artist/album metadata for a track title if known.
func (c *Client) LookupTitle(title string) (TrackMeta, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m, ok := c.titleMap[normalizeTitle(title)]
	return m, ok
}

// SaveCache persists .lbz_cache.json atomically.
func (c *Client) SaveCache() error {
	if c.cacheFile == "" {
		return nil
	}
	c.mu.RLock()
	data, err := json.MarshalIndent(c.titleMap, "", "  ")
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.cacheFile), 0o775); err != nil {
		return err
	}
	tmp := c.cacheFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o664); err != nil {
		return err
	}
	return os.Rename(tmp, c.cacheFile)
}

// FetchCreatedForPlaylists fetches ListenBrainz's generated playlists for username.
func (c *Client) FetchCreatedForPlaylists(ctx context.Context) (json.RawMessage, error) {
	if c.username == "" {
		return nil, errors.New("listenbrainz username empty")
	}
	u := fmt.Sprintf("%s/1/user/%s/playlists/createdfor", c.baseURL, c.username)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "NavidromePlaylistImporter/6.0.0")
	if c.token != "" {
		req.Header.Set("Authorization", "Token "+c.token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("listenbrainz HTTP " + resp.Status)
	}
	var out json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}
