package downloader

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

var authMarkers = []string{
	"__Secure-3PSID",
	"__Secure-1PSID",
	"LOGIN_INFO",
	"SAPISID",
	"SSID",
	"HSID",
}

// CookieManager discovers and rotates valid yt-dlp Netscape cookie files,
// strictly excluding personal/discovery cookies.
type CookieManager struct {
	mu      sync.Mutex
	cookies []string
	idx     int
}

// IsValidCookieFile checks size >= 1000 bytes, non-personal name, and YouTube auth markers.
func IsValidCookieFile(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	if strings.Contains(base, "discovery") || strings.Contains(base, "personal") ||
		strings.Contains(base, "backup") || strings.Contains(base, "_bad") {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() < 1000 {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	content := string(data)
	for _, marker := range authMarkers {
		if strings.Contains(content, marker) {
			return true
		}
	}
	return false
}

// NewCookieManager scans dirs and returns a thread-safe cookie rotator.
func NewCookieManager(explicitPath string, dirs ...string) *CookieManager {
	seen := make(map[string]struct{})
	var list []string
	add := func(p string) {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		if _, ok := seen[abs]; ok {
			return
		}
		if IsValidCookieFile(abs) {
			seen[abs] = struct{}{}
			list = append(list, abs)
		}
	}

	if explicitPath != "" {
		add(explicitPath)
	}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		var names []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".txt") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			add(filepath.Join(d, name))
		}
	}
	return &CookieManager{cookies: list}
}

// Current returns the active cookie path or "".
func (m *CookieManager) Current() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.cookies) == 0 {
		return ""
	}
	return m.cookies[m.idx%len(m.cookies)]
}

// Rotate advances to the next cookie file and returns it.
func (m *CookieManager) Rotate() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.cookies) <= 1 {
		if len(m.cookies) == 1 {
			return m.cookies[0]
		}
		return ""
	}
	m.idx = (m.idx + 1) % len(m.cookies)
	return m.cookies[m.idx]
}
