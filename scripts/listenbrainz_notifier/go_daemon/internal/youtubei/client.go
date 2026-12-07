package youtubei

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const defaultEndpoint = "https://music.youtube.com/youtubei/v1"

// SearchResult represents a minimal resolved track or album from YouTube Music InnerTube.
type SearchResult struct {
	VideoID    string `json:"videoId,omitempty"`
	BrowseID   string `json:"browseId,omitempty"`
	PlaylistID string `json:"playlistId,omitempty"`
	Title      string `json:"title,omitempty"`
	Artist     string `json:"artist,omitempty"`
}

// Client is a lightweight native Go client for YouTube Music's InnerTube API.
type Client struct {
	baseURL    string
	httpClient *http.Client
}

// NewClient constructs a YouTube Music InnerTube client.
func NewClient() *Client {
	return &Client{
		baseURL:    defaultEndpoint,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *Client) post(ctx context.Context, path string, payload map[string]any) (json.RawMessage, error) {
	payload["context"] = map[string]any{
		"client": map[string]any{
			"clientName":    "WEB_REMIX",
			"clientVersion": "1.20241106.01.00",
			"hl":            "en",
			"gl":            "US",
		},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.baseURL, "/")+"/"+strings.TrimLeft(path, "/"), bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")
	req.Header.Set("Origin", "https://music.youtube.com")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("youtubei %s HTTP %d", path, resp.StatusCode)
	}
	return json.RawMessage(body), nil
}

// SearchSongs searches YouTube Music for songs (params="EgWKAQIIAWoKEAMQBBAJEAoQBQ==").
func (c *Client) SearchSongs(ctx context.Context, query string) (json.RawMessage, error) {
	return c.post(ctx, "search", map[string]any{
		"query":  query,
		"params": "EgWKAQIIAWoKEAMQBBAJEAoQBQ==",
	})
}

// SearchAlbums searches YouTube Music for albums (params="EgWKAQIYAWoKEAMQBBAJEAoQBQ==").
func (c *Client) SearchAlbums(ctx context.Context, query string) (json.RawMessage, error) {
	return c.post(ctx, "search", map[string]any{
		"query":  query,
		"params": "EgWKAQIYAWoKEAMQBBAJEAoQBQ==",
	})
}

// Browse retrieves an album/artist/playlist payload by browseId.
func (c *Client) Browse(ctx context.Context, browseID string) (json.RawMessage, error) {
	return c.post(ctx, "browse", map[string]any{
		"browseId": browseID,
	})
}
