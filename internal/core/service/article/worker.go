package article

import (
	"context"
	"errors"
	"log/slog"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/pipeline"
	"github.com/dagulv/kharoborathus/internal/lib/schedule"
	"golang.org/x/sync/errgroup"
)

type Worker struct {
	Store   *postgres.RawPostStore
	Claim   func(context.Context, string) (domain.RawPost, bool, error)
	Status  string
	Process func(context.Context, *slog.Logger, domain.RawPost) error
}

func (w Worker) Run(ctx context.Context, l *slog.Logger, hours schedule.Schedule, concurrency int) error {
	g, ctx := errgroup.WithContext(ctx)
	l = l.With("stage", w.Status)
	for range concurrency {
		g.Go(func() error {
			return hours.Poll(ctx, l, func(ctx context.Context) (bool, error) {
				worked, err := w.Next(ctx, l)
				if worked && err != nil && !outage(err) {
					l.Warn("article attempt failed", "err", err)
					return true, nil
				}
				return worked, err
			})
		})
	}
	return g.Wait()
}

// Only shared outages slow polling. Bad articles wait individually.
func (w Worker) Next(ctx context.Context, l *slog.Logger) (bool, error) {
	claim := w.Claim
	if claim == nil {
		claim = w.Store.ClaimWork
	}
	p, ok, err := claim(ctx, w.Status)
	if err != nil || !ok {
		return false, err
	}
	l = l.With("raw_post_id", p.ID)
	err = w.Process(ctx, l, p)
	if err == nil || errors.Is(err, pipeline.ErrSkip) {
		return true, nil
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	if retryErr := w.Store.Retry(ctx, p, err, !outage(err)); retryErr != nil {
		return false, errors.Join(err, retryErr)
	}
	return true, err
}

func outage(err error) bool {
	return errors.Is(err, port.ErrUnavailable) || errors.Is(err, port.ErrPeakHours)
}
