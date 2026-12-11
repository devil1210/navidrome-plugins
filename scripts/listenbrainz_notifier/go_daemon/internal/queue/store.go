package queue

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// FlexibleYear handles Python JSON where year may be a string, integer, or null.
type FlexibleYear struct {
	Value *string
}

func (y *FlexibleYear) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		y.Value = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		y.Value = &s
		return nil
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err == nil {
		str := fmt.Sprintf("%d", n)
		y.Value = &str
		return nil
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err == nil {
		str := fmt.Sprintf("%.0f", f)
		y.Value = &str
		return nil
	}
	return fmt.Errorf("invalid year value: %s", string(trimmed))
}

func (y FlexibleYear) MarshalJSON() ([]byte, error) {
	if y.Value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*y.Value)
}

// PersistedAlbum mirrors Python ResolvedAlbum in .download_queue.json.
type PersistedAlbum struct {
	URL               string       `json:"url"`
	AlbumName         string       `json:"album_name"`
	ArtistName        string       `json:"artist_name"`
	Tracks            []string     `json:"tracks,omitempty"`
	ResolvedTracks    []string     `json:"resolved_tracks,omitempty"`
	FirstIndex        int          `json:"first_index"`
	IsSingle          bool         `json:"is_single"`
	CoverURL          *string      `json:"cover_url"`
	IsPartial         bool         `json:"is_partial"`
	NavPresentTracks  int          `json:"nav_present_tracks"`
	NavTotalTracks    int          `json:"nav_total_tracks"`
	Year              FlexibleYear `json:"year"`
	OriginalAlbumName *string      `json:"original_album_name,omitempty"`
}

// PersistedTrack mirrors Python ResolvedTrack in .download_queue.json.
type PersistedTrack struct {
	URL        string  `json:"url"`
	Title      string  `json:"title"`
	Artist     string  `json:"artist"`
	FirstIndex int     `json:"first_index"`
	CoverURL   *string `json:"cover_url"`
	AlbumName  *string `json:"album_name"`
	Duration   int     `json:"duration"`
}

// PersistedJob mirrors Python DownloadJob in .download_queue.json.
type PersistedJob struct {
	JobID       string           `json:"job_id"`
	ChatID      string           `json:"chat_id"`
	ThreadID    *string          `json:"thread_id"`
	Title       string           `json:"title"`
	SourceDesc  string           `json:"source_desc"`
	StatusMsgID *int64           `json:"status_msg_id"`
	IsSecondary bool             `json:"is_secondary,omitempty"`
	Albums      []PersistedAlbum `json:"albums"`
	Tracks      []PersistedTrack `json:"tracks"`
}

// PersistedFile mirrors .download_queue.json on disk.
type PersistedFile struct {
	Paused        bool           `json:"paused"`
	SavedAt       float64        `json:"saved_at"`
	Jobs          []PersistedJob `json:"jobs"`
	SecondaryJobs []PersistedJob `json:"secondary_jobs,omitempty"`
}

// AlbumSnapshot is the UI projection for /api/queue.
type AlbumSnapshot struct {
	Index      int     `json:"index"`
	AlbumName  string  `json:"album_name"`
	ArtistName string  `json:"artist_name"`
	Year       *string `json:"year"`
	IsSingle   bool    `json:"is_single"`
	CoverURL   *string `json:"cover_url"`
}

// TrackSnapshot is the UI projection for /api/queue.
type TrackSnapshot struct {
	Index     int     `json:"index"`
	Title     string  `json:"title"`
	Artist    string  `json:"artist"`
	AlbumName *string `json:"album_name"`
}

// JobSnapshot is the UI projection for /api/queue.
type JobSnapshot struct {
	JobID       string          `json:"job_id"`
	Title       string          `json:"title"`
	SourceDesc  string          `json:"source_desc"`
	IsActive    bool            `json:"is_active"`
	IsSecondary bool            `json:"is_secondary,omitempty"`
	AlbumCount  int             `json:"album_count"`
	TrackCount  int             `json:"track_count"`
	Albums      []AlbumSnapshot `json:"albums"`
	Tracks      []TrackSnapshot `json:"tracks"`
}

// Snapshot is returned by GET /api/queue.
type Snapshot struct {
	Paused          bool          `json:"paused"`
	CancelRequested bool          `json:"cancel_requested"`
	ActiveDetails   string        `json:"active_details"`
	CurrentJob      *JobSnapshot  `json:"current_job"`
	PendingJobs     []JobSnapshot `json:"pending_jobs"`
	PendingCount    int           `json:"pending_count"`
	SecondaryJobs   []JobSnapshot `json:"secondary_jobs"`
	SecondaryCount  int           `json:"secondary_count"`
}

// ActionResult is returned by POST /api/* queue endpoints.
type ActionResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// Store manages the thread-safe download queue and .download_queue.json persistence.
type Store struct {
	mu              sync.Mutex
	filePath        string
	paused          bool
	cancelRequested bool
	activeDetails   string
	currentJob      *PersistedJob
	pendingJobs     []PersistedJob
	secondaryJobs   []PersistedJob
	preempted       bool
	onCancelActive  func()
	notifyCh        chan struct{}
}

// NewStore creates a Store backed by filePath and loads existing state if present.
func NewStore(filePath string) (*Store, error) {
	s := &Store{filePath: filePath}
	if err := s.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

// SetCancelActiveFunc registers a hook called when the active download should abort.
func (s *Store) SetCancelActiveFunc(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onCancelActive = fn
}

// Load reads .download_queue.json from disk.
func (s *Store) Load() error {
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		return err
	}
	var pf PersistedFile
	if err := json.Unmarshal(data, &pf); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = pf.Paused
	s.currentJob = nil
	s.pendingJobs = nil
	s.secondaryJobs = append([]PersistedJob(nil), pf.SecondaryJobs...)
	if len(pf.Jobs) > 0 {
		first := pf.Jobs[0]
		s.currentJob = &first
		if len(pf.Jobs) > 1 {
			s.pendingJobs = append([]PersistedJob(nil), pf.Jobs[1:]...)
		}
	}
	return nil
}

func (s *Store) saveLocked() error {
	if s.filePath == "" {
		return nil
	}
	var all []PersistedJob
	if s.currentJob != nil {
		all = append(all, *s.currentJob)
	}
	all = append(all, s.pendingJobs...)
	if all == nil {
		all = []PersistedJob{}
	}
	sec := s.secondaryJobs
	if sec == nil {
		sec = []PersistedJob{}
	}
	pf := PersistedFile{
		Paused:        s.paused,
		SavedAt:       float64(time.Now().UnixNano()) / 1e9,
		Jobs:          all,
		SecondaryJobs: sec,
	}
	data, err := json.Marshal(pf)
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

func serializeJob(j PersistedJob, isActive bool, summaryOnly bool) JobSnapshot {
	var albums []AlbumSnapshot
	var tracks []TrackSnapshot
	if !summaryOnly {
		albums = make([]AlbumSnapshot, 0, len(j.Albums))
		for i, a := range j.Albums {
			albums = append(albums, AlbumSnapshot{
				Index:      i,
				AlbumName:  a.AlbumName,
				ArtistName: a.ArtistName,
				Year:       a.Year.Value,
				IsSingle:   a.IsSingle,
				CoverURL:   a.CoverURL,
			})
		}
		tracks = make([]TrackSnapshot, 0, len(j.Tracks))
		for i, tr := range j.Tracks {
			tracks = append(tracks, TrackSnapshot{
				Index:     i,
				Title:     tr.Title,
				Artist:    tr.Artist,
				AlbumName: tr.AlbumName,
			})
		}
	} else {
		albums = []AlbumSnapshot{}
		tracks = []TrackSnapshot{}
	}
	return JobSnapshot{
		JobID:       j.JobID,
		Title:       j.Title,
		SourceDesc:  j.SourceDesc,
		IsActive:    isActive,
		IsSecondary: j.IsSecondary,
		AlbumCount:  len(j.Albums),
		TrackCount:  len(j.Tracks),
		Albums:      albums,
		Tracks:      tracks,
	}
}

// Snapshot returns a thread-safe JSON view for GET /api/queue.
func (s *Store) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	var current *JobSnapshot
	if s.currentJob != nil {
		snap := serializeJob(*s.currentJob, true, false)
		current = &snap
	}
	pending := make([]JobSnapshot, 0, len(s.pendingJobs))
	for _, j := range s.pendingJobs {
		pending = append(pending, serializeJob(j, false, false))
	}
	secondary := make([]JobSnapshot, 0, len(s.secondaryJobs))
	for _, j := range s.secondaryJobs {
		secondary = append(secondary, serializeJob(j, false, true))
	}
	return Snapshot{
		Paused:          s.paused,
		CancelRequested: s.cancelRequested,
		ActiveDetails:   s.activeDetails,
		CurrentJob:      current,
		PendingJobs:     pending,
		PendingCount:    len(pending),
		SecondaryJobs:   secondary,
		SecondaryCount:  len(secondary),
	}
}

// Pause pauses queue progression.
func (s *Store) Pause() ActionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = true
	_ = s.saveLocked()
	return ActionResult{OK: true, Message: "Cola pausada."}
}

// Resume resumes queue progression.
func (s *Store) Resume() ActionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = false
	_ = s.saveLocked()
	return ActionResult{OK: true, Message: "Cola reanudada."}
}

// CancelCurrent signals cancellation of the currently active job.
func (s *Store) CancelCurrent() ActionResult {
	s.mu.Lock()
	if s.currentJob == nil {
		s.mu.Unlock()
		return ActionResult{OK: false, Message: "No hay descarga activa en curso."}
	}
	s.cancelRequested = true
	s.currentJob = nil
	fn := s.onCancelActive
	_ = s.saveLocked()
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
	return ActionResult{OK: true, Message: "Cancelación de descarga actual solicitada."}
}

// CancelAll cancels the active job and clears all pending jobs.
func (s *Store) CancelAll() ActionResult {
	s.mu.Lock()
	s.cancelRequested = true
	s.currentJob = nil
	s.pendingJobs = nil
	fn := s.onCancelActive
	_ = s.saveLocked()
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
	return ActionResult{OK: true, Message: "Cola vaciada y descargas canceladas."}
}

// MoveJob reorders a pending job ("top", "up", "down").
func (s *Store) MoveJob(jobID, direction string) ActionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i := range s.pendingJobs {
		if s.pendingJobs[i].JobID == jobID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ActionResult{OK: false, Message: "Trabajo no encontrado en la cola pendiente."}
	}
	switch direction {
	case "top":
		if idx > 0 {
			j := s.pendingJobs[idx]
			copy(s.pendingJobs[1:idx+1], s.pendingJobs[0:idx])
			s.pendingJobs[0] = j
		}
	case "up":
		if idx > 0 {
			s.pendingJobs[idx-1], s.pendingJobs[idx] = s.pendingJobs[idx], s.pendingJobs[idx-1]
		}
	case "down":
		if idx < len(s.pendingJobs)-1 {
			s.pendingJobs[idx], s.pendingJobs[idx+1] = s.pendingJobs[idx+1], s.pendingJobs[idx]
		}
	default:
		return ActionResult{OK: false, Message: "Dirección inválida."}
	}
	_ = s.saveLocked()
	return ActionResult{OK: true, Message: "Orden de cola actualizado."}
}

// RemoveJob removes a pending job by ID.
func (s *Store) RemoveJob(jobID string) ActionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.pendingJobs {
		if s.pendingJobs[i].JobID == jobID {
			s.pendingJobs = append(s.pendingJobs[:i], s.pendingJobs[i+1:]...)
			_ = s.saveLocked()
			return ActionResult{OK: true, Message: "Trabajo eliminado de la cola."}
		}
	}
	return ActionResult{OK: false, Message: "Trabajo no encontrado en la cola pendiente."}
}

// MoveSecondaryJob reorders a job inside secondaryJobs ("top", "up", "down").
func (s *Store) MoveSecondaryJob(jobID, direction string) ActionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i := range s.secondaryJobs {
		if s.secondaryJobs[i].JobID == jobID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ActionResult{OK: false, Message: "Trabajo no encontrado en la cola secundaria."}
	}
	switch direction {
	case "top":
		if idx > 0 {
			j := s.secondaryJobs[idx]
			copy(s.secondaryJobs[1:idx+1], s.secondaryJobs[0:idx])
			s.secondaryJobs[0] = j
		}
	case "up":
		if idx > 0 {
			s.secondaryJobs[idx-1], s.secondaryJobs[idx] = s.secondaryJobs[idx], s.secondaryJobs[idx-1]
		}
	case "down":
		if idx < len(s.secondaryJobs)-1 {
			s.secondaryJobs[idx], s.secondaryJobs[idx+1] = s.secondaryJobs[idx+1], s.secondaryJobs[idx]
		}
	default:
		return ActionResult{OK: false, Message: "Dirección inválida."}
	}
	_ = s.saveLocked()
	return ActionResult{OK: true, Message: "Orden de cola secundaria actualizado."}
}

// RemoveSecondaryJob removes a job from secondaryJobs by ID.
func (s *Store) RemoveSecondaryJob(jobID string) ActionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.secondaryJobs {
		if s.secondaryJobs[i].JobID == jobID {
			s.secondaryJobs = append(s.secondaryJobs[:i], s.secondaryJobs[i+1:]...)
			_ = s.saveLocked()
			return ActionResult{OK: true, Message: "Eliminado de la cola secundaria."}
		}
	}
	return ActionResult{OK: false, Message: "Trabajo no encontrado en la cola secundaria."}
}

// PromoteSecondaryJob moves a job from secondaryJobs to the primary queue,
// preempting any currently running secondary job.
func (s *Store) PromoteSecondaryJob(jobID string) ActionResult {
	s.mu.Lock()
	idx := -1
	for i := range s.secondaryJobs {
		if s.secondaryJobs[i].JobID == jobID {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return ActionResult{OK: false, Message: "Trabajo no encontrado en la cola secundaria."}
	}
	job := s.secondaryJobs[idx]
	s.secondaryJobs = append(s.secondaryJobs[:idx], s.secondaryJobs[idx+1:]...)
	job.IsSecondary = false
	s.pendingJobs = append(s.pendingJobs, job)

	var preemptCancel func()
	if s.currentJob != nil && s.currentJob.IsSecondary && s.onCancelActive != nil {
		pausedSec := *s.currentJob
		s.secondaryJobs = append([]PersistedJob{pausedSec}, s.secondaryJobs...)
		s.currentJob = nil
		s.preempted = true
		s.activeDetails = "Priorizando artista promovido desde cola secundaria..."
		preemptCancel = s.onCancelActive
		s.onCancelActive = nil
	}
	_ = s.saveLocked()
	ch := s.ensureNotifyCh()
	s.mu.Unlock()

	if preemptCancel != nil {
		preemptCancel()
	}
	select {
	case ch <- struct{}{}:
	default:
	}
	return ActionResult{OK: true, Message: "Movido a la cola principal con prioridad."}
}

func (s *Store) findJobLocked(jobID string) (*PersistedJob, bool) {
	if s.currentJob != nil && s.currentJob.JobID == jobID {
		return s.currentJob, true
	}
	for i := range s.pendingJobs {
		if s.pendingJobs[i].JobID == jobID {
			return &s.pendingJobs[i], false
		}
	}
	return nil, false
}

// MoveAlbum reorders an album inside a job, protecting index 0 of the active job.
func (s *Store) MoveAlbum(jobID string, albumIndex int, direction string) ActionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, isActive := s.findJobLocked(jobID)
	if job == nil {
		return ActionResult{OK: false, Message: "Trabajo no encontrado."}
	}
	if albumIndex < 0 || albumIndex >= len(job.Albums) {
		return ActionResult{OK: false, Message: "Índice de álbum fuera de rango."}
	}
	minIdx := 0
	if isActive {
		if albumIndex == 0 {
			return ActionResult{OK: false, Message: "No se puede mover el álbum que se está descargando actualmente."}
		}
		minIdx = 1
	}
	switch direction {
	case "top":
		if albumIndex > minIdx {
			alb := job.Albums[albumIndex]
			copy(job.Albums[minIdx+1:albumIndex+1], job.Albums[minIdx:albumIndex])
			job.Albums[minIdx] = alb
		}
	case "up":
		if albumIndex > minIdx {
			job.Albums[albumIndex-1], job.Albums[albumIndex] = job.Albums[albumIndex], job.Albums[albumIndex-1]
		}
	case "down":
		if albumIndex < len(job.Albums)-1 {
			job.Albums[albumIndex], job.Albums[albumIndex+1] = job.Albums[albumIndex+1], job.Albums[albumIndex]
		}
	default:
		return ActionResult{OK: false, Message: "Dirección inválida."}
	}
	_ = s.saveLocked()
	return ActionResult{OK: true, Message: "Álbum reordenado."}
}

// RemoveAlbum removes an album from a job, protecting index 0 of the active job.
func (s *Store) RemoveAlbum(jobID string, albumIndex int) ActionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, isActive := s.findJobLocked(jobID)
	if job == nil {
		return ActionResult{OK: false, Message: "Trabajo no encontrado."}
	}
	if albumIndex < 0 || albumIndex >= len(job.Albums) {
		return ActionResult{OK: false, Message: "Índice de álbum fuera de rango."}
	}
	if isActive && albumIndex == 0 {
		return ActionResult{OK: false, Message: "No se puede eliminar el álbum que se está descargando actualmente."}
	}
	job.Albums = append(job.Albums[:albumIndex], job.Albums[albumIndex+1:]...)
	if !isActive && len(job.Albums) == 0 && len(job.Tracks) == 0 {
		for i := range s.pendingJobs {
			if s.pendingJobs[i].JobID == jobID {
				s.pendingJobs = append(s.pendingJobs[:i], s.pendingJobs[i+1:]...)
				break
			}
		}
	}
	_ = s.saveLocked()
	return ActionResult{OK: true, Message: "Álbum eliminado de la cola."}
}
