package queue

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoreRoundTripAndReorder(t *testing.T) {
	dir := t.TempDir()
	qPath := filepath.Join(dir, ".download_queue.json")
	raw := `{
  "paused": false,
  "saved_at": 1733583906.123,
  "jobs": [
    {
      "job_id": "job1",
      "chat_id": "133994080",
      "thread_id": null,
      "title": "Active Job",
      "source_desc": "Daily",
      "status_msg_id": 42,
      "albums": [
        {"url": "u0", "album_name": "Alb0", "artist_name": "Art0", "year": 1978, "is_single": false, "cover_url": null, "first_index": 0},
        {"url": "u1", "album_name": "Alb1", "artist_name": "Art1", "year": "2024", "is_single": true, "cover_url": null, "first_index": 1},
        {"url": "u2", "album_name": "Alb2", "artist_name": "Art2", "year": null, "is_single": false, "cover_url": null, "first_index": 2}
      ],
      "tracks": []
    },
    {
      "job_id": "job2",
      "chat_id": "133994080",
      "thread_id": null,
      "title": "Pending Job",
      "source_desc": "Manual",
      "status_msg_id": null,
      "albums": [
        {"url": "u3", "album_name": "Alb3", "artist_name": "Art3", "year": null, "is_single": false, "cover_url": null, "first_index": 0}
      ],
      "tracks": []
    }
  ]
}`
	if err := os.WriteFile(qPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := NewStore(qPath)
	if err != nil {
		t.Fatal(err)
	}

	// Active album 0 is protected
	if res := s.MoveAlbum("job1", 0, "down"); res.OK {
		t.Fatalf("expected active album 0 move to fail")
	}
	if res := s.RemoveAlbum("job1", 0); res.OK {
		t.Fatalf("expected active album 0 remove to fail")
	}
	// Moving album 2 to top on active job puts it at index 1
	if res := s.MoveAlbum("job1", 2, "top"); !res.OK {
		t.Fatalf("expected move to top to succeed: %s", res.Message)
	}
	snap := s.Snapshot()
	if snap.CurrentJob == nil || snap.CurrentJob.Albums[1].AlbumName != "Alb2" {
		t.Fatalf("expected Alb2 at index 1, got %+v", snap.CurrentJob)
	}

	// Removing last album of pending job removes the job
	if res := s.RemoveAlbum("job2", 0); !res.OK {
		t.Fatalf("expected remove pending album to succeed: %s", res.Message)
	}
	if got := s.Snapshot().PendingCount; got != 0 {
		t.Fatalf("expected 0 pending jobs, got %d", got)
	}

	// Reload from disk verifies atomic persistence
	s2, err := NewStore(qPath)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Snapshot().CurrentJob.Albums[1].AlbumName != "Alb2" {
		t.Fatalf("persisted order mismatch")
	}

	// Secondary queue reorder, promote, and remove
	s2.EnqueueSecondary(PersistedJob{JobID: "secA", Title: "Artist A"})
	s2.EnqueueSecondary(PersistedJob{JobID: "secB", Title: "Artist B"})
	if res := s2.MoveSecondaryJob("secB", "top"); !res.OK {
		t.Fatalf("MoveSecondaryJob top failed: %s", res.Message)
	}
	if s2.Snapshot().SecondaryJobs[0].JobID != "secB" {
		t.Fatalf("expected secB first")
	}
	if res := s2.PromoteSecondaryJob("secB"); !res.OK {
		t.Fatalf("PromoteSecondaryJob failed: %s", res.Message)
	}
	snap2 := s2.Snapshot()
	if snap2.SecondaryCount != 1 || snap2.PendingCount != 1 || snap2.PendingJobs[0].JobID != "secB" {
		t.Fatalf("unexpected state after promote: pending=%d secondary=%d", snap2.PendingCount, snap2.SecondaryCount)
	}
	if res := s2.RemoveSecondaryJob("secA"); !res.OK || s2.Snapshot().SecondaryCount != 0 {
		t.Fatalf("RemoveSecondaryJob failed")
	}
}
