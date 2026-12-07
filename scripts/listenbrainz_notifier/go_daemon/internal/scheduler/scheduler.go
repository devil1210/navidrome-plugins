package scheduler

import (
	"context"
	"time"
)

// Start runs onSync periodically at the configured interval until ctx is cancelled.
func Start(ctx context.Context, interval time.Duration, onSync func(ctx context.Context)) {
	if interval <= 0 || onSync == nil {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			onSync(ctx)
		}
	}
}
