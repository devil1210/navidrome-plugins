package downloader

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"jams-bot/internal/runner"
)

var blockKeywords = []string{
	"sign in to confirm",
	"confirm you're not a bot",
	"age-restricted",
	"http error 403",
	"too many requests",
	"rate-limited",
	"cookies are no longer valid",
}

// IsBlockError classifies yt-dlp stderr lines (handling typographic apostrophes).
func IsBlockError(stderrLine string) bool {
	norm := strings.ToLower(strings.ReplaceAll(stderrLine, "’", "'"))
	for _, kw := range blockKeywords {
		if strings.Contains(norm, kw) {
			return true
		}
	}
	return false
}

// CleanupTempFiles removes orphan .part, .ytdl, and .tmp files after cancel/timeout.
func CleanupTempFiles(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".ytdl") || strings.HasSuffix(name, ".tmp") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// FlatTrack represents an entry returned by yt-dlp --flat-playlist --dump-single-json.
type FlatTrack struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Duration int    `json:"duration"`
}

// FetchTracklist runs yt-dlp --flat-playlist --dump-single-json as an ephemeral subprocess.
func FetchTracklist(ctx context.Context, ytdlpBin, url, cookiePath string) ([]FlatTrack, error) {
	if ytdlpBin == "" {
		ytdlpBin = "yt-dlp"
	}
	args := []string{
		"--flat-playlist",
		"--dump-single-json",
		"--skip-download",
		"--quiet",
		"--no-warnings",
		"--source-address", "0.0.0.0",
		"--js-runtimes", "deno",
		"--js-runtimes", "quickjs",
	}
	if cookiePath != "" {
		args = append(args, "--cookies", cookiePath)
	}
	args = append(args, url)

	var outBuf strings.Builder
	err := runner.RunCommandWithInput(ctx, "", nil, nil, func(line string) {
		outBuf.WriteString(line)
	}, ytdlpBin, args...)
	if err != nil {
		return nil, fmt.Errorf("yt-dlp tracklist failed: %w", err)
	}
	var parsed struct {
		Entries []FlatTrack `json:"entries"`
	}
	if err := json.Unmarshal([]byte(outBuf.String()), &parsed); err != nil {
		return nil, err
	}
	return parsed.Entries, nil
}

// BuildDownloadArgs builds the exact yt-dlp CLI arguments matching modules/downloader/core.py.
func BuildDownloadArgs(url, targetDir, cookiePath string, isPlaylist bool, playlistItems string) []string {
	outTmpl := filepath.Join(targetDir, "%(artist,creator,uploader)s - %(title)s.%(ext)s")
	if isPlaylist {
		outTmpl = filepath.Join(targetDir, "%(playlist_index)02d - %(artist,creator,uploader)s - %(title)s.%(ext)s")
	}
	args := []string{
		"-f", "ba[ext=m4a]/ba",
		"-o", outTmpl,
		"--trim-filenames", "140",
		"--no-overwrites",
		"--no-write-thumbnail",
		"--windows-filenames",
		"-N", "4",
		"--remote-components", "ejs:github",
		"--embed-metadata",
		"-i",
		"-R", "3",
		"--fragment-retries", "3",
		"--file-access-retries", "3",
		"--socket-timeout", "30",
		"--quiet",
		"--source-address", "0.0.0.0",
		"--js-runtimes", "deno",
		"--js-runtimes", "quickjs",
		"--sleep-interval", "2",
		"--max-sleep-interval", "3",
		"--newline",
		"--progress",
	}
	if cookiePath != "" {
		args = append(args, "--cookies", cookiePath)
	}
	if playlistItems != "" {
		args = append(args, "--playlist-items", playlistItems)
	}
	return append(args, url)
}
