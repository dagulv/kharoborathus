package source

import (
	"cmp"
	"context"
	"errors"
	"log/slog"

	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/pipeline"
)

// nextKnown archives a stored post for a release list. The post itself never changes.
func (s *Service) nextKnown(ctx context.Context, l *slog.Logger) (bool, error) {
	if s.HistoryLLM == nil {
		return false, nil
	}

	k, ok, err := s.RawPostStore.ClaimKnown(ctx)
	if err != nil || !ok {
		return false, err
	}

	fail := func(reason string) (bool, error) {
		return true, s.RawPostStore.FailKnown(ctx, k, reason)
	}
	// The claim already set the wait before the next attempt.
	retry := func(cause error) (bool, error) {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		l.Warn("read known release", "url", k.Post.URL, "err", cause)
		return true, nil
	}

	p := k.Post
	// Extraction keeps the longest text, so the stored one could win over the page.
	p.Content = ""

	p, err = s.checkDomain(ctx, p)
	if errors.Is(err, pipeline.ErrSkip) {
		return fail("domain blocked")
	}
	if err != nil {
		return true, err
	}

	p, err = s.fetch(ctx, p)
	// Without stored text, fetch only skips on a network error.
	if errors.Is(err, pipeline.ErrSkip) {
		return retry(err)
	}
	if err != nil {
		return true, err
	}

	p.URL = cmp.Or(p.FinalURL, p.URL)
	p, err = s.Extract(ctx, l, p)
	if errors.Is(err, pipeline.ErrSkip) {
		return fail("no content found")
	}
	if err != nil {
		return true, err
	}

	// A redirect can lead to a blocked domain.
	p, err = s.checkDomain(ctx, p)
	if errors.Is(err, pipeline.ErrSkip) {
		return fail("domain blocked")
	}
	if err != nil {
		return true, err
	}

	body, digest, e, err := s.read(ctx, p, k.Target)
	if errors.Is(err, port.ErrUnavailable) || errors.Is(err, port.ErrPeakHours) {
		return true, errors.Join(err, s.RawPostStore.DelayKnown(ctx, k))
	}
	if err != nil {
		return retry(err)
	}
	if e == nil {
		return fail("unusable text")
	}

	k.Post = p
	archived, err := s.RawPostStore.ArchiveKnown(ctx, k, body, digest, e)
	if err != nil {
		return true, err
	}
	if !archived {
		return fail("newer revision or already archived")
	}

	return true, nil
}
