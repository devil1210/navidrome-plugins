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

// Enqueue appends a job to the queue, persists it, and wakes the worker.
func (s *Store) Enqueue(job PersistedJob) {
	s.mu.Lock()
	s.pendingJobs = append(s.pendingJobs, job)
	_ = s.saveLocked()
	ch := s.ensureNotifyCh()
	s.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

// SetActiveDetails updates the live status line shown in /api/queue.
func (s *Store) SetActiveDetails(details string) {
	s.mu.Lock()
	s.activeDetails = details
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

// StartWorker runs the sequential FIFO download loop until ctx is cancelled.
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

		if s.currentJob == nil && len(s.pendingJobs) > 0 {
			next := s.pendingJobs[0]
			s.pendingJobs = s.pendingJobs[1:]
			s.currentJob = &next
			s.cancelRequested = false
			_ = s.saveLocked()
		}

		var jobCopy *PersistedJob
		if s.currentJob != nil {
			j := *s.currentJob
			jobCopy = &j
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

		jobCtx, cancel := context.WithCancel(ctx)
		s.SetCancelActiveFunc(cancel)
		_ = execFn(jobCtx, *jobCopy)
		cancel()
		s.SetCancelActiveFunc(nil)

		// If the daemon itself is shutting down (SIGTERM/SIGINT), preserve currentJob
		// in .download_queue.json so it resumes automatically on next startup.
		if ctx.Err() != nil {
			return
		}

		s.mu.Lock()
		if s.currentJob != nil && s.currentJob.JobID == jobCopy.JobID {
			s.currentJob = nil
		}
		s.activeDetails = ""
		s.cancelRequested = false
		_ = s.saveLocked()
		s.mu.Unlock()
	}
}

var _ = sync.Mutex{}
