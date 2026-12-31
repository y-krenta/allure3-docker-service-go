package auth

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func startPurge(t *testing.T, d *Denylist, interval time.Duration) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.RunPurge(ctx, interval)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("purge loop did not stop after cancellation")
		}
	})
	return cancel, done
}

type purgeLogWriter struct {
	entries chan string
}

func (w *purgeLogWriter) Write(p []byte) (int, error) {
	select {
	case w.entries <- string(p):
	default:
	}
	return len(p), nil
}

// TestRunPurgeRemovesExpiredEntriesOnRepeatedTicks checks that the loop
// removes expired entries added both before and after a sweep, keeping live ones.
func TestRunPurgeRemovesExpiredEntriesOnRepeatedTicks(t *testing.T) {
	d := openTestDenylist(t, filepath.Join(t.TempDir(), "revoked.db"))
	require.NoError(t, d.Revoke("expired before start", time.Now().Add(-time.Hour)))
	require.NoError(t, d.Revoke("still valid", time.Now().Add(time.Hour)))
	startPurge(t, d, 10*time.Millisecond)

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		revoked, err := d.Revoked("expired before start")
		assert.NoError(c, err)
		assert.False(c, revoked)
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, d.Revoke("expired after first sweep", time.Now().Add(-time.Hour)))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		revoked, err := d.Revoked("expired after first sweep")
		assert.NoError(c, err)
		assert.False(c, revoked)
	}, 5*time.Second, 10*time.Millisecond)

	revoked, err := d.Revoked("still valid")
	require.NoError(t, err)
	assert.True(t, revoked)
}

// TestRunPurgeStopsOnCancellation checks that cancellation ends the loop
// without waiting for its next hourly tick, allowing the database to close.
func TestRunPurgeStopsOnCancellation(t *testing.T) {
	d := openTestDenylist(t, filepath.Join(t.TempDir(), "revoked.db"))
	cancel, done := startPurge(t, d, time.Hour)

	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("purge loop waited for a tick instead of observing cancellation")
	}
	require.NoError(t, d.Revoke("database remains open", time.Now().Add(time.Hour)))
}

// TestRunPurgeLogsErrorsAndKeepsRunning checks that database errors are
// logged at error level and do not prevent attempts on subsequent ticks.
func TestRunPurgeLogsErrorsAndKeepsRunning(t *testing.T) {
	writer := &purgeLogWriter{entries: make(chan string, 16)}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(writer, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	d := openTestDenylist(t, filepath.Join(t.TempDir(), "revoked.db"))
	require.NoError(t, d.Close())
	cancel, done := startPurge(t, d, 10*time.Millisecond)

	for range 2 {
		select {
		case entry := <-writer.entries:
			var record map[string]any
			require.NoError(t, json.Unmarshal([]byte(entry), &record))
			assert.Equal(t, "ERROR", record["level"])
			assert.NotEmpty(t, record["err"])
		case <-done:
			t.Fatal("purge loop stopped after a database error")
		case <-time.After(5 * time.Second):
			t.Fatal("purge loop did not log repeated database errors")
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("purge loop did not stop after errors and cancellation")
	}
}
