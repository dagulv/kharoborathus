package enrich

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

func age(t *testing.T, f fixture) {
	t.Helper()

	if _, err := f.db.Exec(context.Background(), `UPDATE raw_posts SET created_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
}

func TestCatchUp(t *testing.T) {
	f := setup(t)
	raws := []domain.RawPost{
		f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0),
		f.rawPost(t, true, "https://own.example/2", domain.StatusFailed, 1),
	}
	age(t, f)

	if err := f.s.catchUp(context.Background(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	for _, r := range raws {
		if _, ok := f.post(t, r.URL); !ok {
			t.Errorf("%s not enriched", r.URL)
		}
	}
}

func TestPeakCatchUp(t *testing.T) {
	f := setup(t)
	f.llm.schedule = closed
	urgent := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
	calm := f.rawPost(t, true, "https://own.example/2", domain.StatusAccepted, 0)
	age(t, f)
	f.score(t, urgent.ID, ptr(0.9), "10 minutes")
	f.score(t, calm.ID, ptr(0.5), "10 minutes")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { done <- f.s.Run(ctx, make(chan string), slog.New(slog.DiscardHandler)) }()

	deadline := time.Now().Add(10 * time.Second)

	for time.Now().Before(deadline) {
		if _, ok := f.post(t, urgent.URL); ok {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	cancel()
	<-done

	if _, ok := f.post(t, urgent.URL); !ok {
		t.Error("urgent post not enriched at peak")
	}

	if _, ok := f.post(t, calm.URL); ok {
		t.Error("non-urgent post enriched at peak")
	}

	if f.llm.calls != 1 {
		t.Errorf("llm calls %d, want 1", f.llm.calls)
	}
}

func TestCatchUpStopsOnError(t *testing.T) {
	f := setup(t)
	f.llm.err = errors.New("deepseek 400")
	first := f.rawPost(t, true, "https://own.example/1", domain.StatusAccepted, 0)
	second := f.rawPost(t, true, "https://own.example/2", domain.StatusAccepted, 0)
	age(t, f)

	if err := f.s.catchUp(context.Background(), slog.New(slog.DiscardHandler)); err == nil {
		t.Error("no error")
	}

	failed := 0
	for _, r := range []domain.RawPost{first, second} {
		if f.raw(t, r.ID).Status == domain.StatusFailed {
			failed++
		}
	}

	if failed != 1 || f.llm.calls != 1 {
		t.Errorf("failed %d, llm calls %d", failed, f.llm.calls)
	}
}
