package navidrome

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// OneOrMany handles Subsonic JSON fields that may be either an object T or []T.
type OneOrMany[T any] []T

func (o *OneOrMany[T]) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*o = nil
		return nil
	}
	if trimmed[0] == '[' {
		var slice []T
		if err := json.Unmarshal(trimmed, &slice); err != nil {
			return err
		}
		*o = slice
		return nil
	}
	var single T
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return err
	}
	*o = []T{single}
	return nil
}

// Playlist represents a Subsonic playlist summary or detail.
type Playlist struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Comment   string          `json:"comment"`
	Changed   *string         `json:"changed"`
	SongCount int             `json:"songCount"`
	Entry     OneOrMany[Song] `json:"entry"`
}

// Song represents a Subsonic song entry.
type Song struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	AlbumID  string `json:"albumId"`
	Track    int    `json:"track"`
	Duration int    `json:"duration"`
}

// Album represents a Subsonic album entry.
type Album struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Artist    string          `json:"artist"`
	SongCount int             `json:"songCount"`
	Year      int             `json:"year"`
	Song      OneOrMany[Song] `json:"song"`
}

// Client is a pooled Subsonic/Navidrome REST client.
type Client struct {
	baseURL    string
	publicURL  string
	user       string
	password   string
	httpClient *http.Client
	songsCache *TTLCache[string, []Song]
	albumCache *TTLCache[string, []Album]
}

// NewClient constructs a Navidrome Subsonic client.
func NewClient(baseURL, user, password, publicURL string) *Client {
	if publicURL == "" {
		publicURL = baseURL
	}
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		publicURL:  strings.TrimRight(publicURL, "/"),
		user:       user,
		password:   password,
		httpClient: &http.Client{Timeout: 15 * time.Second},
		songsCache: NewTTLCache[string, []Song](600*time.Second, 500),
		albumCache: NewTTLCache[string, []Album](600*time.Second, 500),
	}
}

func (c *Client) authQuery(extra url.Values) url.Values {
	saltBytes := make([]byte, 6)
	_, _ = rand.Read(saltBytes)
	salt := hex.EncodeToString(saltBytes)
	sum := md5.Sum([]byte(c.password + salt))
	token := hex.EncodeToString(sum[:])

	q := url.Values{}
	for k, vals := range extra {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	q.Set("u", c.user)
	q.Set("t", token)
	q.Set("s", salt)
	q.Set("v", "1.16.1")
	q.Set("c", "listenbrainz-jams-notifier")
	q.Set("f", "json")
	return q
}

func (c *Client) call(ctx context.Context, endpoint string, extra url.Values, out any) error {
	u := fmt.Sprintf("%s/rest/%s?%s", c.baseURL, endpoint, c.authQuery(extra).Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("navidrome %s HTTP %d", endpoint, resp.StatusCode)
	}

	var envelope struct {
		SubsonicResponse json.RawMessage `json:"subsonic-response"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return err
	}
	var status struct {
		Status string `json:"status"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(envelope.SubsonicResponse, &status); err != nil {
		return err
	}
	if status.Status != "ok" {
		if status.Error != nil {
			return fmt.Errorf("subsonic error %d: %s", status.Error.Code, status.Error.Message)
		}
		return fmt.Errorf("subsonic status=%s", status.Status)
	}
	if out != nil {
		return json.Unmarshal(envelope.SubsonicResponse, out)
	}
	return nil
}

// GetPlaylists returns all playlists from Navidrome.
func (c *Client) GetPlaylists(ctx context.Context) ([]Playlist, error) {
	var resp struct {
		Playlists struct {
			Playlist OneOrMany[Playlist] `json:"playlist"`
		} `json:"playlists"`
	}
	if err := c.call(ctx, "getPlaylists.view", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Playlists.Playlist, nil
}

// GetPlaylist returns a single playlist with entries and comment.
func (c *Client) GetPlaylist(ctx context.Context, id string) (*Playlist, error) {
	q := url.Values{}
	q.Set("id", id)
	var resp struct {
		Playlist Playlist `json:"playlist"`
	}
	if err := c.call(ctx, "getPlaylist.view", q, &resp); err != nil {
		return nil, err
	}
	return &resp.Playlist, nil
}

// SearchAlbums searches Navidrome albums via search3.view.
func (c *Client) SearchAlbums(ctx context.Context, query string, count int) ([]Album, error) {
	key := fmt.Sprintf("%s|%d", strings.ToLower(strings.TrimSpace(query)), count)
	if cached, ok := c.albumCache.Get(key); ok {
		return cached, nil
	}
	q := url.Values{}
	q.Set("query", query)
	q.Set("albumCount", strconv.Itoa(count))
	q.Set("songCount", "0")
	q.Set("artistCount", "0")
	var resp struct {
		SearchResult3 struct {
			Album OneOrMany[Album] `json:"album"`
		} `json:"searchResult3"`
	}
	if err := c.call(ctx, "search3.view", q, &resp); err != nil {
		return nil, err
	}
	c.albumCache.Set(key, resp.SearchResult3.Album)
	return resp.SearchResult3.Album, nil
}

// SearchSongs searches Navidrome songs via search3.view.
func (c *Client) SearchSongs(ctx context.Context, query string, count int) ([]Song, error) {
	key := fmt.Sprintf("%s|%d", strings.ToLower(strings.TrimSpace(query)), count)
	if cached, ok := c.songsCache.Get(key); ok {
		return cached, nil
	}
	q := url.Values{}
	q.Set("query", query)
	q.Set("songCount", strconv.Itoa(count))
	q.Set("albumCount", "0")
	q.Set("artistCount", "0")
	var resp struct {
		SearchResult3 struct {
			Song OneOrMany[Song] `json:"song"`
		} `json:"searchResult3"`
	}
	if err := c.call(ctx, "search3.view", q, &resp); err != nil {
		return nil, err
	}
	c.songsCache.Set(key, resp.SearchResult3.Song)
	return resp.SearchResult3.Song, nil
}

// StartScan triggers a Navidrome library scan.
func (c *Client) StartScan(ctx context.Context, fullScan bool) error {
	q := url.Values{}
	if fullScan {
		q.Set("fullScan", "true")
	}
	return c.call(ctx, "startScan.view", q, nil)
}

// UpdatePlaylistComment updates the comment field of a Navidrome playlist.
func (c *Client) UpdatePlaylistComment(ctx context.Context, playlistID, comment string) error {
	q := url.Values{}
	q.Set("playlistId", playlistID)
	q.Set("comment", comment)
	return c.call(ctx, "updatePlaylist.view", q, nil)
}
