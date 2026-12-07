package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchedulerTicksAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var count atomic.Int32
	done := make(chan struct{})
	go func() {
		Start(ctx, 20*time.Millisecond, func(_ context.Context) {
			if count.Add(1) >= 2 {
				cancel()
			}
		})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("scheduler did not stop on context cancel")
	}
	if count.Load() < 2 {
		t.Fatalf("expected >=2 ticks, got %d", count.Load())
	}
}
