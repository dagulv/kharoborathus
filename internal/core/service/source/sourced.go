package source

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	work "github.com/dagulv/kharoborathus/internal/core/service/article"
	"github.com/dagulv/kharoborathus/internal/lib/pipeline"
	"golang.org/x/sync/errgroup"
)

const (
	DomainPace = time.Second * 5
	workers    = 5
)

// Keyed by domain.Source.Adapter. Backfills get their own lane per adapter, so a long archive never
// holds up live sources. Third-party requests go to calls, one row each in the logs table.
func Run(ctx context.Context, s *Service, fetchers map[string]port.Fetcher, l, calls *slog.Logger) error {
	g, ctx := errgroup.WithContext(ctx)
	ins := make(map[string]chan domain.Source, len(fetchers))

	posts := make([]<-chan domain.RawPost, 0, len(fetchers))

	for name, f := range fetchers {
		in := make(chan domain.Source)
		ins[name] = in
		posts = append(posts, lane(ctx, l.With("adapter", name), calls, in, f.Fetch))

		b, ok := f.(port.Backfiller)
		if !ok {
			continue
		}

		g.Go(func() error {
			return s.Schedule.Poll(ctx, l, func(ctx context.Context) (bool, error) {
				return s.SourceStore.Backfill(ctx, name, func(src domain.Source, a port.Archive) error {
					return b.Backfill(ctx, calls.With("source_id", src.ID), src.URL, a)
				})
			})
		})
	}
	go route(ctx, s.sourceStream(ctx, l.WithGroup("sourceStream")), ins, l, "unknown adapter")

	for _, w := range s.workers() {
		g.Go(func() error { return w.Run(ctx, l, s.Schedule, workers) })
	}
	g.Go(func() error {
		return pipeline.New[domain.RawPost]().
			Next(workers, func(ctx context.Context, _ *slog.Logger, p domain.RawPost) (domain.RawPost, error) {
				return s.claim(ctx, p)
			}).
			Run(ctx, l, pipeline.Merge(ctx, posts...))
	})
	return g.Wait()
}

func (s *Service) workers() []work.Worker {
	return []work.Worker{
		{Store: s.RawPostStore, Status: domain.StatusPending, Process: s.ingest},
		{Store: s.RawPostStore, Status: domain.StatusExtracted, Process: s.evaluate},
	}
}

// lane reads sources, workers at a time, and gives each post its source and language.
func lane(ctx context.Context, l, calls *slog.Logger, sources <-chan domain.Source, read func(context.Context, *slog.Logger, string) (<-chan domain.RawPost, error)) <-chan domain.RawPost {
	return pipeline.New[domain.Source]().
		NextCh(workers, func(ctx context.Context, l *slog.Logger, in <-chan domain.Source) <-chan domain.RawPost {
			out := make(chan domain.RawPost)

			go func() {
				defer close(out)

				for source := range in {
					posts, err := read(ctx, calls.With("source_id", source.ID), source.URL)
					if errors.Is(err, port.ErrNoArchive) {
						l.Info("no archive", "source", source.ID, "url", source.URL, "err", err)
						continue
					}

					if err != nil {
						l.Error("read source", "source", source.ID, "url", source.URL, "err", err)
						continue
					}

					for p := range posts {
						p.SourceID = source.ID
						p.Lang = cmp.Or(normalizeLang(p.Lang), source.Lang)

						select {
						case out <- p:
						case <-ctx.Done():
							return
						}
					}
				}
			}()

			return out
		}).
		Stream(ctx, l, sources)
}

// Closing every input ends each plugin's stream, which ends the merge and so Run.
func route(ctx context.Context, sources <-chan domain.Source, ins map[string]chan domain.Source, l *slog.Logger, missing string) {
	defer func() {
		for _, c := range ins {
			close(c)
		}
	}()

	for {
		var source domain.Source

		select {
		case s, ok := <-sources:
			if !ok {
				return
			}

			source = s
		case <-ctx.Done():
			return
		}

		c, ok := ins[source.Adapter]
		if !ok {
			l.Error(missing, "adapter", source.Adapter, "source", source.ID)
			continue
		}

		select {
		case c <- source:
		case <-ctx.Done():
			return
		}
	}
}

// Claimed before the fetch, so every step and call logs against the raw post. A url another
// sync owns, or one already done, is skipped.
func (s *Service) claim(ctx context.Context, p domain.RawPost) (domain.RawPost, error) {
	claimed, ok, err := s.RawPostStore.EnqueueRawPost(ctx, p)
	if err != nil {
		return p, err
	}

	if !ok {
		return p, pipeline.ErrSkip
	}

	return claimed, nil
}
