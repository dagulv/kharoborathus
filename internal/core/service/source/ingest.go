package source

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

func (s *Service) ingest(ctx context.Context, l *slog.Logger, p domain.RawPost) error {
	var err error
	discovered := p.DiscoveryPostID != ""
	if discovered {
		if p, err = s.checkDomain(ctx, p); err != nil {
			return err
		}
	}

	if p, err = s.fetch(ctx, p); err != nil {
		return err
	}

	if discovered {
		if p, err = s.resolveLink(ctx, p); err != nil {
			return err
		}
	}

	if p, err = s.Extract(ctx, l, p); err != nil {
		return err
	}

	if discovered {
		fromPostID, err := s.RawPostStore.FromPost(ctx, p.DiscoveryPostID)
		if err != nil {
			return err
		}
		if p, err = s.matchSource(ctx, p, fromPostID); err != nil {
			return err
		}
	}

	setMarkdown(l, &p)
	setLang(&p)
	setSimhash(&p)
	_, err = s.RawPostStore.SaveContent(ctx, p)
	return err
}

// A feed item keeps its feed content when its article fails to fetch.
func (s *Service) fetch(ctx context.Context, p domain.RawPost) (domain.RawPost, error) {
	page, finalURL, err := s.Pages.Page(ctx, s.callsFor(p.ID, domain.StepFetch), p.URL)
	if ctx.Err() != nil {
		return p, ctx.Err()
	}

	input := map[string]any{"url": p.URL}
	output := map[string]any{"bytes": len(page), "finalUrl": finalURL, "feedChars": len(p.Content)}

	if err != nil && p.Content == "" {
		p, stopErr := s.stop(ctx, p, domain.StatusFailed, domain.StepFetch, "fetch failed: "+err.Error(), input, output)
		return p, fmt.Errorf("%w: fetch failed: %v", stopErr, err)
	}

	reason := ""
	if err != nil {
		reason = "article fetch failed, kept feed content: " + err.Error()
	}

	p.RawContent, p.FinalURL = string(page), finalURL
	s.step(ctx, p.ID, domain.StepFetch, domain.OutcomePassed, reason, input, output)

	return p, nil
}
