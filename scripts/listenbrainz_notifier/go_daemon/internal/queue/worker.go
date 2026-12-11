package queue

import (
	"context"
	"sync"
	"time"
)

// JobExecutor runs a single download job and returns nil on completion.
type JobExecutor func(ctx context.Context, job PersistedJob) error

func (s *Store) ensureNotifyCh() chan struct{} {
	if s.notifyCh == nil {
		s.notifyCh = make(chan struct{}, 1)
	}
	return s.notifyCh
}

func (s *Store) signal() {
	s.mu.Lock()
	ch := s.ensureNotifyCh()
	s.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Enqueue appends a high-priority primary job, immediately preempting any active
// secondary job (putting the secondary job's remaining items back at the front of secondaryJobs).
func (s *Store) Enqueue(job PersistedJob) {
	job.IsSecondary = false
	s.mu.Lock()
	s.pendingJobs = append(s.pendingJobs, job)
	var preemptCancel func()
	if s.currentJob != nil && s.currentJob.IsSecondary && s.onCancelActive != nil {
		pausedSec := *s.currentJob
		s.secondaryJobs = append([]PersistedJob{pausedSec}, s.secondaryJobs...)
		s.currentJob = nil
		s.preempted = true
		s.activeDetails = "Pausando cola secundaria por solicitud prioritaria..."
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
}

// EnqueueSecondary appends a low-priority background job that only runs when
// the primary queue is completely idle (ignoring duplicate JobIDs).
func (s *Store) EnqueueSecondary(job PersistedJob) bool {
	job.IsSecondary = true
	s.mu.Lock()
	if s.currentJob != nil && s.currentJob.JobID == job.JobID {
		s.mu.Unlock()
		return false
	}
	for i := range s.secondaryJobs {
		if s.secondaryJobs[i].JobID == job.JobID {
			s.mu.Unlock()
			return false
		}
	}
	s.secondaryJobs = append(s.secondaryJobs, job)
	_ = s.saveLocked()
	ch := s.ensureNotifyCh()
	s.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
	return true
}

// ClearSecondary removes all queued secondary jobs (without cancelling an active primary job).
func (s *Store) ClearSecondary() ActionResult {
	s.mu.Lock()
	s.secondaryJobs = nil
	var cancelSec func()
	if s.currentJob != nil && s.currentJob.IsSecondary {
		s.currentJob = nil
		s.cancelRequested = true
		cancelSec = s.onCancelActive
	}
	_ = s.saveLocked()
	s.mu.Unlock()
	if cancelSec != nil {
		cancelSec()
	}
	return ActionResult{OK: true, Message: "Cola secundaria vaciada."}
}

// SetActiveDetails updates the live status line shown in /api/queue if jobID matches.
func (s *Store) SetActiveDetails(jobID, details string) {
	s.mu.Lock()
	if jobID == "" || (s.currentJob != nil && s.currentJob.JobID == jobID) {
		s.activeDetails = details
	}
	s.mu.Unlock()
}

// UpdateActiveJobItems updates the remaining albums/tracks of the active job and persists atomically.
func (s *Store) UpdateActiveJobItems(jobID string, albums []PersistedAlbum, tracks []PersistedTrack) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.currentJob == nil || s.currentJob.JobID != jobID {
		return
	}
	if albums != nil {
		s.currentJob.Albums = albums
	}
	if tracks != nil {
		s.currentJob.Tracks = tracks
	}
	_ = s.saveLocked()
}

// StartWorker runs the sequential FIFO download loop with primary-over-secondary priority.
func (s *Store) StartWorker(ctx context.Context, execFn JobExecutor) {
	s.mu.Lock()
	ch := s.ensureNotifyCh()
	s.mu.Unlock()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return
		}

		s.mu.Lock()
		if s.paused {
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-ch:
			case <-ticker.C:
			}
			continue
		}

		// Primary queue always takes precedence over secondary queue.
		if s.currentJob == nil && len(s.pendingJobs) > 0 {
			next := s.pendingJobs[0]
			s.pendingJobs = s.pendingJobs[1:]
			s.currentJob = &next
			s.cancelRequested = false
			s.preempted = false
			_ = s.saveLocked()
		} else if s.currentJob == nil && len(s.secondaryJobs) > 0 {
			next := s.secondaryJobs[0]
			s.secondaryJobs = s.secondaryJobs[1:]
			s.currentJob = &next
			s.cancelRequested = false
			s.preempted = false
			_ = s.saveLocked()
		}

		var jobCopy *PersistedJob
		var jobCtx context.Context
		var cancel context.CancelFunc
		if s.currentJob != nil {
			j := *s.currentJob
			jobCopy = &j
			jobCtx, cancel = context.WithCancel(ctx)
			s.onCancelActive = cancel
		}
		s.mu.Unlock()

		if jobCopy == nil {
			select {
			case <-ctx.Done():
				return
			case <-ch:
			case <-ticker.C:
			}
			continue
		}

		_ = execFn(jobCtx, *jobCopy)
		cancel()

		// Preserve currentJob across daemon shutdown (SIGTERM/SIGINT).
		if ctx.Err() != nil {
			s.mu.Lock()
			s.onCancelActive = nil
			s.mu.Unlock()
			return
		}

		s.mu.Lock()
		s.onCancelActive = nil
		if s.currentJob != nil && s.currentJob.JobID == jobCopy.JobID {
			s.currentJob = nil
		}
		if !s.preempted {
			s.activeDetails = ""
		}
		s.preempted = false
		s.cancelRequested = false
		_ = s.saveLocked()
		s.mu.Unlock()
	}
}

var _ = sync.Mutex{}
