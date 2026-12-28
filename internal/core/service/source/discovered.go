package source

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/pipeline"
)

// Older links and pages are stale news.
const discoveredWindow = 7

// Turns discovery_posts into raw posts with step 1's stages.
type Discovered struct {
	Service *Service
	Store   *postgres.DiscoveredStore
}

func (d Discovered) Run(ctx context.Context, l *slog.Logger) error {
	return d.Service.Schedule.Poll(ctx, l, func(ctx context.Context) (bool, error) { return d.next(ctx, l) })
}

func (d Discovered) next(ctx context.Context, l *slog.Logger) (bool, error) {
	link, ok, err := d.Store.EnqueuePending(ctx, discoveredWindow)
	if err == nil && link.RawID != "" {
		d.Service.step(ctx, link.RawID, domain.StepFoundBy, domain.OutcomePassed, "", map[string]any{
			"discoveryPostId": link.ID,
			"fromPostId":      link.FromPostID,
			"searchQueryId":   link.QueryID,
		}, nil)
	}
	if err != nil || ok {
		return ok, err
	}
	return d.Service.nextKnown(ctx, l)
}

func (s *Service) checkDomain(ctx context.Context, p domain.RawPost) (domain.RawPost, error) {
	// Checked before the fetch, so a blocked domain gets no request.
	domainIn := map[string]any{"domainId": p.DomainID}

	_, blocked, err := s.SourceStore.DomainSource(ctx, p.DomainID)
	if err != nil {
		return p, err
	}

	if blocked {
		return s.stop(ctx, p, domain.StatusFailed, domain.StepDomainCheck, "domain blocked", domainIn, nil)
	}

	s.step(ctx, p.ID, domain.StepDomainCheck, domain.OutcomePassed, "", domainIn, nil)

	return p, nil
}

func (s *Service) resolveLink(ctx context.Context, p domain.RawPost) (domain.RawPost, error) {
	// The post is published at the url the link led to, which another raw post may already have.
	if p.FinalURL != "" && p.FinalURL != p.URL {
		moved, err := s.RawPostStore.MoveURL(ctx, p, p.FinalURL)
		if err != nil {
			return p, err
		}

		if !moved {
			return s.stop(ctx, p, domain.StatusDuplicate, domain.StepDuplicateCheck, "redirects to an already stored url", map[string]any{"finalUrl": p.FinalURL}, nil)
		}

		p.URL = p.FinalURL
	}

	p.Lang = normalizeLang(htmlLang([]byte(p.RawContent)))

	return p, nil
}

func (s *Service) matchSource(ctx context.Context, p domain.RawPost, fromPostID string) (domain.RawPost, error) {
	dateIn := map[string]any{"postedAt": p.PostedAt, "windowDays": discoveredWindow}

	stale := p.PostedAt != nil && p.PostedAt.Before(time.Now().AddDate(0, 0, -discoveredWindow))

	target, err := s.RawPostStore.ResearchTarget(ctx, p.DiscoveryPostID)
	if err != nil {
		return p, err
	}

	// A release list only feeds the private archive, so this precedes the window and the override.
	if target.List {
		return s.keepPrivate(ctx, p, target, "release list; archived for research", "release list; not archived", dateIn)
	}

	if stale && !p.Override {
		reason := fmt.Sprintf("posted %s, older than %d days", p.PostedAt.Format(time.DateOnly), discoveredWindow)
		return s.keepPrivate(ctx, p, target, "outside news window; archived for research", reason, dateIn)
	}

	reason := ""
	if stale {
		reason = "manual override"
	}

	s.step(ctx, p.ID, domain.StepDateWindow, domain.OutcomePassed, reason, dateIn, nil)

	source, blocked, err := s.SourceStore.DomainSource(ctx, p.DomainID)
	if err != nil {
		return p, err
	}

	matchIn := map[string]any{"domainId": p.DomainID}

	if blocked {
		return s.stop(ctx, p, domain.StatusFailed, domain.StepSourceMatch, "source blocked", matchIn, nil)
	}

	proposed := source.ID == ""

	if proposed {
		baseURL, err := domain.BaseURL(cmp.Or(p.FinalURL, p.URL))
		if err != nil {
			return s.stop(ctx, p, domain.StatusFailed, domain.StepSourceMatch, "no base url: "+err.Error(), matchIn, nil)
		}

		if source.ID, err = s.SourceStore.CreateProposed(ctx, p.DomainID, baseURL, fromPostID); err != nil {
			return p, err
		}
	}

	p.SourceID = source.ID
	if p.Lang == "" {
		p.Lang = source.Lang
	}

	s.step(ctx, p.ID, domain.StepSourceMatch, domain.OutcomePassed, "", matchIn, map[string]any{"sourceId": source.ID, "proposed": proposed})

	return p, nil
}

// Stops a post short of the news, archiving it first when it is research evidence.
func (s *Service) keepPrivate(ctx context.Context, p domain.RawPost, target domain.ResearchTarget, archivedReason, reason string, input map[string]any) (domain.RawPost, error) {
	archived, err := s.archive(ctx, p, target)
	if err != nil {
		return p, err
	}

	if !archived {
		return s.stop(ctx, p, domain.StatusRejected, domain.StepDateWindow, reason, input, nil)
	}

	s.step(ctx, p.ID, domain.StepDateWindow, domain.OutcomeStopped, archivedReason, input, map[string]bool{"archived": true})
	p.Status = domain.StatusRejected

	return p, pipeline.ErrSkip
}

func htmlLang(page []byte) string {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return ""
	}

	lang, _ := doc.Find("html").Attr("lang")

	return lang
}
