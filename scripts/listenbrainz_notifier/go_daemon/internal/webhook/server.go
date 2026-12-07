package webhook

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var safeFilenameRe = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// CommandDispatcher handles /api/add, /add, and /api/command triggers.
type CommandDispatcher func(cmdText, chatID string, threadID any)

// Options configures the Webhook HTTP server (:8085).
type Options struct {
	CookiesDir           string
	DiscoveryCookiesPath string
	DefaultChatID        string
	OnCommand            CommandDispatcher
}

// NewHandler builds the CORS-enabled HTTP handler for :8085.
func NewHandler(opts Options) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		setCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/" || r.URL.Path == "/health" || r.URL.Path == "/status" || r.URL.Path == "/api/health"):
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"service": "navidrome-telegram-bot",
				"status":  "running",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/cookies":
			files := listCookieFiles(opts.CookiesDir)
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":    true,
				"files": files,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/cookies":
			handleSaveCookies(w, r, opts)
		case r.Method == http.MethodPost && (r.URL.Path == "/api/add" || r.URL.Path == "/add" || r.URL.Path == "/api/command"):
			handleCommand(w, r, opts)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return mux
}

func setCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
}

func writeJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}

func listCookieFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{}
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".txt") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	if files == nil {
		return []string{}
	}
	return files
}

func handleSaveCookies(w http.ResponseWriter, r *http.Request, opts Options) {
	var body struct {
		CookiesTxt string `json:"cookies_txt"`
		Target     string `json:"target"`
		Filename   string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "JSON inválido."})
		return
	}
	cookiesTxt := strings.TrimSpace(body.CookiesTxt)
	if cookiesTxt == "" || !strings.Contains(cookiesTxt, "# Netscape HTTP Cookie File") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Formato Netscape cookies.txt inválido o vacío."})
		return
	}

	target := strings.ToLower(strings.TrimSpace(body.Target))
	if target == "" {
		target = "burner_alie"
	}

	var destPaths []string
	switch target {
	case "burner_alie":
		destPaths = []string{filepath.Join(opts.CookiesDir, "burner_alie.txt")}
	case "discovery":
		destPaths = []string{opts.DiscoveryCookiesPath}
	case "both":
		destPaths = []string{filepath.Join(opts.CookiesDir, "burner_alie.txt"), opts.DiscoveryCookiesPath}
	case "custom":
		stem := strings.TrimSuffix(strings.TrimSpace(body.Filename), ".txt")
		stem = strings.Trim(safeFilenameRe.ReplaceAllString(stem, "_"), "_")
		if stem == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Nombre de archivo inválido."})
			return
		}
		destPaths = []string{filepath.Join(opts.CookiesDir, stem+".txt")}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Destino desconocido: " + target})
		return
	}

	var savedNames []string
	for _, p := range destPaths {
		if err := os.MkdirAll(filepath.Dir(p), 0o775); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, []byte(cookiesTxt+"\n"), 0o644); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := os.Rename(tmp, p); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		_ = os.Chmod(p, 0o644)
		savedNames = append(savedNames, filepath.Base(p))
	}

	linesCount := 0
	for _, ln := range strings.Split(cookiesTxt, "\n") {
		ln = strings.TrimSpace(ln)
		if ln != "" && !strings.HasPrefix(ln, "#") {
			linesCount++
		}
	}
	hasSAPISID := strings.Contains(cookiesTxt, "SAPISID")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"saved_to":     savedNames,
		"cookie_count": linesCount,
		"has_sapisid":  hasSAPISID,
		"message":      "Cookies guardadas.",
	})
}

func handleCommand(w http.ResponseWriter, r *http.Request, opts Options) {
	var body struct {
		URL      string `json:"url"`
		Text     string `json:"text"`
		Command  string `json:"command"`
		ChatID   string `json:"chat_id"`
		ThreadID any    `json:"thread_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "JSON inválido."})
		return
	}
	raw := strings.TrimSpace(body.URL)
	if raw == "" {
		raw = strings.TrimSpace(body.Text)
	}
	if raw == "" {
		raw = strings.TrimSpace(body.Command)
	}
	if raw == "" || raw == "undefined" || raw == "null" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Campo 'url' requerido o inválido."})
		return
	}
	cmdText := raw
	if !strings.HasPrefix(cmdText, "/") {
		cmdText = "/add " + cmdText
	}
	chatID := strings.TrimSpace(body.ChatID)
	if chatID == "" {
		chatID = opts.DefaultChatID
	}
	if opts.OnCommand != nil {
		go opts.OnCommand(cmdText, chatID, body.ThreadID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"command": cmdText,
		"chat_id": chatID,
		"message": "Comando enviado al bot correctamente.",
	})
}
