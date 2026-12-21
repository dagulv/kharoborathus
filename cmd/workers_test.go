package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/lib/dbtest"
)

func TestPauseAndResume(t *testing.T) {
	store := postgres.NewStatsStore(dbtest.New(t))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := store.Pause(ctx, false); err != nil {
		t.Fatal(err)
	}
	events := make(chan string, 4)
	done := make(chan error, 1)
	go func() {
		done <- supervise(ctx, &store, slog.Default(), func(work context.Context) error {
			events <- "started"
			<-work.Done()
			events <- "stopped"
			return work.Err()
		})
	}()
	for i, want := range []string{"started", "stopped", "started"} {
		select {
		case got := <-events:
			if got != want {
				t.Fatal(got)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if i < 2 {
			if err := store.Pause(ctx, i == 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
