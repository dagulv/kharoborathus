package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
)

// Keep HTTP and housekeeping available while the ingestion group is stopped.
// Wait for the previous group to exit before allowing a restart.
func supervise(ctx context.Context, s *postgres.StatsStore, l *slog.Logger, run func(context.Context) error) error {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	var nextSample time.Time
	var cancel context.CancelFunc
	var done chan error
	for {
		if time.Now().After(nextSample) {
			if err := s.SampleSize(ctx); err != nil {
				l.Warn("sample database size", "err", err)
			}
			nextSample = time.Now().Add(time.Hour)
		}
		paused, err := s.Paused(ctx)
		if err != nil {
			l.Error("read ingestion state", "err", err)
			paused = true
		}
		if !paused && done == nil {
			cancel, done = startWorkers(ctx, run)
		}
		if paused && done != nil {
			cancel()
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				return err
			}
			done = nil
		}
		select {
		case <-ctx.Done():
			if done != nil {
				cancel()
				<-done
			}
			return ctx.Err()
		case err := <-done:
			cancel()
			return err
		case <-tick.C:
		}
	}
}

func startWorkers(ctx context.Context, run func(context.Context) error) (context.CancelFunc, chan error) {
	work, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- run(work) }()
	return cancel, done
}
