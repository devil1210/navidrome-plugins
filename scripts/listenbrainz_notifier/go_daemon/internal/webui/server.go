package webui

import (
	_ "embed"
	"encoding/json"
	"net/http"

	"jams-bot/internal/queue"
)

//go:embed index.html
var indexHTML []byte

// NewHandler returns the HTTP handler for the Queue Web UI (:8787).
func NewHandler(store *queue.Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/index.html":
			if r.Method != http.MethodGet {
				writeJSON(w, http.StatusMethodNotAllowed, queue.ActionResult{OK: false, Message: "Método no permitido"})
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(indexHTML)
		case "/api/queue":
			if r.Method != http.MethodGet {
				writeJSON(w, http.StatusMethodNotAllowed, queue.ActionResult{OK: false, Message: "Método no permitido"})
				return
			}
			writeJSON(w, http.StatusOK, store.Snapshot())
		case "/api/pause":
			if !requirePost(w, r) {
				return
			}
			writeJSON(w, http.StatusOK, store.Pause())
		case "/api/resume":
			if !requirePost(w, r) {
				return
			}
			writeJSON(w, http.StatusOK, store.Resume())
		case "/api/cancel_current":
			if !requirePost(w, r) {
				return
			}
			writeJSON(w, http.StatusOK, store.CancelCurrent())
		case "/api/cancel_all":
			if !requirePost(w, r) {
				return
			}
			writeJSON(w, http.StatusOK, store.CancelAll())
		case "/api/secondary/clear":
			if !requirePost(w, r) {
				return
			}
			writeJSON(w, http.StatusOK, store.ClearSecondary())
		case "/api/secondary/enqueue":
			if !requirePost(w, r) {
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			var req queue.PersistedJob
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.JobID == "" {
				writeJSON(w, http.StatusBadRequest, queue.ActionResult{OK: false, Message: "Job inválido"})
				return
			}
			if !store.EnqueueSecondary(req) {
				writeJSON(w, http.StatusOK, queue.ActionResult{OK: false, Message: "El trabajo ya existe en la cola secundaria."})
				return
			}
			writeJSON(w, http.StatusOK, queue.ActionResult{OK: true, Message: "Añadido a cola secundaria."})
		case "/api/secondary/move":
			if !requirePost(w, r) {
				return
			}
			var req struct {
				JobID     string `json:"job_id"`
				Direction string `json:"direction"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, queue.ActionResult{OK: false, Message: "JSON inválido"})
				return
			}
			writeJSON(w, http.StatusOK, store.MoveSecondaryJob(req.JobID, req.Direction))
		case "/api/secondary/remove":
			if !requirePost(w, r) {
				return
			}
			var req struct {
				JobID string `json:"job_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, queue.ActionResult{OK: false, Message: "JSON inválido"})
				return
			}
			writeJSON(w, http.StatusOK, store.RemoveSecondaryJob(req.JobID))
		case "/api/secondary/promote":
			if !requirePost(w, r) {
				return
			}
			var req struct {
				JobID string `json:"job_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, queue.ActionResult{OK: false, Message: "JSON inválido"})
				return
			}
			writeJSON(w, http.StatusOK, store.PromoteSecondaryJob(req.JobID))
		case "/api/job/move":
			if !requirePost(w, r) {
				return
			}
			var req struct {
				JobID     string `json:"job_id"`
				Direction string `json:"direction"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, queue.ActionResult{OK: false, Message: "JSON inválido"})
				return
			}
			writeJSON(w, http.StatusOK, store.MoveJob(req.JobID, req.Direction))
		case "/api/job/remove":
			if !requirePost(w, r) {
				return
			}
			var req struct {
				JobID string `json:"job_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, queue.ActionResult{OK: false, Message: "JSON inválido"})
				return
			}
			writeJSON(w, http.StatusOK, store.RemoveJob(req.JobID))
		case "/api/album/move":
			if !requirePost(w, r) {
				return
			}
			var req struct {
				JobID      string `json:"job_id"`
				AlbumIndex int    `json:"album_index"`
				Direction  string `json:"direction"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, queue.ActionResult{OK: false, Message: "JSON inválido"})
				return
			}
			writeJSON(w, http.StatusOK, store.MoveAlbum(req.JobID, req.AlbumIndex, req.Direction))
		case "/api/album/remove":
			if !requirePost(w, r) {
				return
			}
			var req struct {
				JobID      string `json:"job_id"`
				AlbumIndex int    `json:"album_index"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				writeJSON(w, http.StatusBadRequest, queue.ActionResult{OK: false, Message: "JSON inválido"})
				return
			}
			writeJSON(w, http.StatusOK, store.RemoveAlbum(req.JobID, req.AlbumIndex))
		default:
			if r.Method == http.MethodGet {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
			} else {
				writeJSON(w, http.StatusNotFound, queue.ActionResult{OK: false, Message: "Endpoint no encontrado"})
			}
		}
	})
	return mux
}

func requirePost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, queue.ActionResult{OK: false, Message: "Método no permitido"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	return true
}

func writeJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}
