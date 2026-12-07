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

		jobCtx, cancel := context.WithTimeout(ctx, 45*time.Minute)
		s.SetCancelActiveFunc(cancel)
		_ = execFn(jobCtx, *jobCopy)
		cancel()
		s.SetCancelActiveFunc(nil)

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
