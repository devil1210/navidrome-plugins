package queue

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkerProcessesAndCancels(t *testing.T) {
	s, err := NewStore(filepath.Join(t.TempDir(), ".download_queue.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ran atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go s.StartWorker(ctx, func(jCtx context.Context, job PersistedJob) error {
		ran.Add(1)
		s.SetActiveDetails("Descargando " + job.Title)
		return nil
	})

	s.Enqueue(PersistedJob{
		JobID: "j1",
		Title: "Test Job",
		Albums: []PersistedAlbum{{
			URL:        "https://example.com",
			AlbumName:  "Album 1",
			ArtistName: "Artist 1",
		}},
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ran.Load() == 1 && s.Snapshot().CurrentJob == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected worker to finish job j1, ran=%d snap=%+v", ran.Load(), s.Snapshot())
}
