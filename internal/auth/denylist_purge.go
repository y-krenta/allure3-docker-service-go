package auth

import (
	"context"
	"log/slog"
	"time"
)

func (d *Denylist) RunPurge(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			err := d.Purge(time.Now())
			if err != nil {
				slog.Error("failed to purge auth denylist", "err", err)
			}

		}
	}
}
