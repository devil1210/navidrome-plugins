package config

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// TelegramTarget represents a chat and optional forum topic thread ID.
type TelegramTarget struct {
	ChatID   string
	ThreadID string
}

// Config holds daemon configuration loaded from environment and .env.
type Config struct {
	WorkDir              string
	NavidromeURL         string
	NavidromeUser        string
	NavidromePassword    string
	NavidromePublicURL   string
	TelegramBotToken     string
	TelegramTargets      []TelegramTarget
	TelegramQuoteStyle   string
	PlaylistNames        []string
	FallbackToTrack      bool
	DaemonIntervalMin    int
	MaxAlbumsPerSync     int
	DownloadMusicDir     string
	LibraryMusicDir      string
	DownloadUID          int
	DownloadGID          int
	YtdlCookiesPath      string
	DiscoveryCookiesPath string
	CookiesDir           string
	QueueWebPort         int
	WebhookPort          int
	QueueFile            string
	StateFile            string
	LockFile             string
}

// LoadDotEnv reads key=value pairs from path without overriding existing env vars.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
	return scanner.Err()
}

// Load loads Config using optional envPath (falling back to workDir/.env).
func Load(workDir, envPath string) *Config {
	if workDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workDir = cwd
		} else {
			workDir = "."
		}
	}
	cfgFile := envPath
	if cfgFile == "" {
		cfgFile = filepath.Join(workDir, ".env")
	}
	_ = LoadDotEnv(cfgFile)

	rawNames := getEnv("PLAYLIST_NAMES", "Daily Jams,daily-jams,Discover Weekly")
	var playlists []string
	for _, p := range strings.Split(rawNames, ",") {
		if s := strings.TrimSpace(p); s != "" {
			playlists = append(playlists, s)
		}
	}

	discoveryCookie := strings.TrimSpace(os.Getenv("DISCOVERY_COOKIES_PATH"))
	if discoveryCookie == "" {
		discoveryCookie = filepath.Join(workDir, "discovery_cookies.txt")
	}

	return &Config{
		WorkDir:              workDir,
		NavidromeURL:         getEnv("NAVIDROME_URL", "http://localhost:4533"),
		NavidromeUser:        getEnv("NAVIDROME_USER", "admin"),
		NavidromePassword:    os.Getenv("NAVIDROME_PASSWORD"),
		NavidromePublicURL:   getEnv("NAVIDROME_PUBLIC_URL", "https://navi.sp-core.vip"),
		TelegramBotToken:     strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN")),
		TelegramTargets:      parseTargets(os.Getenv("TELEGRAM_CHAT_ID"), os.Getenv("TELEGRAM_THREAD_ID")),
		TelegramQuoteStyle:   getEnv("TELEGRAM_QUOTE_STYLE", "blockquote"),
		PlaylistNames:        playlists,
		FallbackToTrack:      parseBool(getEnv("FALLBACK_TO_TRACK", "true")),
		DaemonIntervalMin:    getEnvInt("DAEMON_INTERVAL_MINUTES", 30),
		MaxAlbumsPerSync:     getEnvInt("MAX_ALBUMS_PER_SYNC", 20),
		DownloadMusicDir:     getEnv("DOWNLOAD_MUSIC_DIR", "/var/tmp/music_downloads"),
		LibraryMusicDir:      getEnv("LIBRARY_MUSIC_DIR", "/media/music"),
		DownloadUID:          getEnvInt("DOWNLOAD_UID", 1000),
		DownloadGID:          getEnvInt("DOWNLOAD_GID", 1000),
		YtdlCookiesPath:      strings.TrimSpace(os.Getenv("YTDL_COOKIES_PATH")),
		DiscoveryCookiesPath: discoveryCookie,
		CookiesDir:           getEnv("COOKIES_DIR", "/media/music/cookies"),
		QueueWebPort:         getEnvInt("QUEUE_WEB_PORT", 8787),
		WebhookPort:          getEnvInt("NOTIFIER_WEBHOOK_PORT", 8085),
		QueueFile:            filepath.Join(workDir, ".download_queue.json"),
		StateFile:            filepath.Join(workDir, ".state.json"),
		LockFile:             filepath.Join(workDir, ".daemon.lock"),
	}
}

func parseTargets(rawChats, defaultThread string) []TelegramTarget {
	var out []TelegramTarget
	defaultThread = strings.TrimSpace(defaultThread)
	for _, part := range strings.Split(rawChats, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if idx := strings.IndexByte(part, ':'); idx > 0 {
			out = append(out, TelegramTarget{
				ChatID:   strings.TrimSpace(part[:idx]),
				ThreadID: strings.TrimSpace(part[idx+1:]),
			})
		} else {
			out = append(out, TelegramTarget{
				ChatID:   part,
				ThreadID: defaultThread,
			})
		}
	}
	return out
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes":
		return true
	default:
		return false
	}
}
