package enrich

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
)

const (
	maxRetries   = 10
	maxProposals = 5

	urgencyThreshold = 0.8
	// Posts claiming a peak slot per UTC day. Retries and the rare double call share a slot.
	peakCap       = 200
	urgencyMaxAge = 6 * time.Hour
)

type Service struct {
	DB         *database.Database
	RawPosts   *postgres.RawPostStore
	Posts      *postgres.PostStore
	Tags       *postgres.TagStore
	Categories *postgres.CategoryStore
	Entities   *postgres.EntityStore
	Events     *postgres.EventStore
	LLM        port.LLM
	// Nil when Jev is not configured. Posts then get proposed keys only.
	Classifier port.Classifier
	SearchIDs  chan<- string
	// New discovery_posts ids, for discovered ingest.
	DiscoveredIDs chan<- string
	// Third-party requests and pipeline steps, one row each in the logs table.
	Calls *slog.Logger

	tags tagCache
}

type answer struct {
	Summary  string                     `json:"summary"`
	Tags     []postgres.Proposal        `json:"tags"`
	Events   []discovery.Mention        `json:"events"`
	Entities []postgres.ExtractedEntity `json:"entities"`
}

// A closed schedule or shutdown is not an attempt. Any other error fails the raw post and counts a retry.
func (s *Service) Enrich(ctx context.Context, l *slog.Logger, rawPostID string) error {
	post, found, rushed, err := s.enrich(ctx, l, rawPostID)
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// The window can close while Jev runs. That is a closed schedule, not a failure.
	if errors.Is(err, port.ErrPeakHours) {
		return nil
	}

	if err != nil {
		domain.LogStep(ctx, s.callsFor(rawPostID, domain.StepEnrich), domain.OutcomeError, err.Error(), nil, nil)

		if ferr := s.RawPosts.FailEnrich(context.WithoutCancel(ctx), rawPostID); ferr != nil {
			return fmt.Errorf("%w, and %w", err, ferr)
		}

		return err
	}

	if post.ID != "" {
		out := map[string]any{
			"postId":  post.ID,
			"tags":    post.Tags,
			"summary": post.ShortContent,
		}
		if rushed != nil {
			out["peak"] = true
			out["urgency"] = *rushed
		}

		domain.LogStep(ctx, s.callsFor(rawPostID, domain.StepEnrich), domain.OutcomePassed, "", nil, out)
		domain.LogStep(ctx, s.callsFor(rawPostID, domain.StepDiscover), domain.OutcomePassed, "", nil, map[string]any{
			"queries": found.Queries,
			"links":   len(found.Links),
		})
	}

	for _, id := range found.Queries {
		discovery.Enqueue(s.SearchIDs, l, id)
	}

	for _, id := range found.Links {
		discovery.EnqueueLink(s.DiscoveredIDs, l, id)
	}

	return nil
}

func (s *Service) callsFor(rawPostID, step string) *slog.Logger {
	return s.Calls.With("raw_post_id", rawPostID, "step", step)
}

// post has no id when enrich skipped the raw post. rushed is the urgency when the call ran at peak.
func (s *Service) enrich(ctx context.Context, l *slog.Logger, rawPostID string) (domain.Post, discovery.Found, *float64, error) {
	p, err := s.RawPosts.GetRawPost(ctx, rawPostID)
	if err != nil {
		return domain.Post{}, discovery.Found{}, nil, err
	}

	if p.Status != domain.StatusAccepted && (p.Status != domain.StatusFailed || p.RetryCount >= maxRetries) {
		return domain.Post{}, discovery.Found{}, nil, nil
	}

	current, err := s.Posts.PostCurrent(ctx, p.URL, p.CreatedAt)
	if err != nil || current {
		return domain.Post{}, discovery.Found{}, nil, err
	}

	peak := !s.LLM.Schedule().Active(time.Now())
	if peak && !urgent(p) {
		return domain.Post{}, discovery.Found{}, nil, nil
	}

	l = l.With("raw_post_id", p.ID, "url", p.URL)
	calls := s.callsFor(p.ID, domain.StepEnrich)

	set, err := s.tags.get(ctx, p.Lang, s.loadTags)
	if err != nil {
		return domain.Post{}, discovery.Found{}, nil, err
	}

	classifiable := set.classifiable

	var tags []string

	// Before DeepSeek, so a Jev outage never wastes a paid call.
	if s.Classifier != nil {
		if tags, err = jevTags(ctx, s.Classifier, calls, p.Lang, p.Title, p.Content, set.categories, classifiable); err != nil {
			return domain.Post{}, discovery.Found{}, nil, err
		}
	}

	var quality []string

	for _, t := range classifiable {
		if t.Type == domain.TagTypeQuality && t.Status == domain.StatusActive {
			quality = append(quality, t.Key)
		}
	}

	categoryKeys := make([]string, len(set.categories))
	for i, c := range set.categories {
		categoryKeys[i] = c.Key
	}

	prompt, err := userPrompt(p.Lang, p.Title, p.Authors, set.keys, quality, categoryKeys, p.Content, set.entityKeys)
	if err != nil {
		return domain.Post{}, discovery.Found{}, nil, err
	}

	var rushed *float64

	// The window can open while Jev runs. Then the call needs no slot.
	peak = peak && !s.LLM.Schedule().Active(time.Now())

	if peak {
		claimed, err := s.RawPosts.ClaimPeakSlot(ctx, p.ID, peakCap)
		if err != nil {
			return domain.Post{}, discovery.Found{}, nil, err
		}

		// The post waits for the next window or the next day's slots.
		if !claimed {
			domain.LogStep(ctx, calls, domain.OutcomeStopped, "cap reached", nil, nil)
			return domain.Post{}, discovery.Found{}, nil, nil
		}

		rushed = p.Urgency
	}

	temp := 0.2

	var a answer

	if err := s.LLM.Unmarshal(ctx, calls, port.Request{System: systemPrompt, Prompt: prompt, Temperature: &temp, Peak: peak}, &a); err != nil {
		return domain.Post{}, discovery.Found{}, nil, fmt.Errorf("err enrich answer: %w", err)
	}

	trusted, err := s.Posts.Trusted(ctx, p.SourceID)
	if err != nil {
		return domain.Post{}, discovery.Found{}, nil, err
	}

	proposals := make([]postgres.Proposal, 0, maxProposals)

	for _, t := range a.Tags {
		t.Key = discovery.TagKey(t.Key)
		if blankKey(t.Key) || len(proposals) == maxProposals {
			continue
		}

		categories := make([]string, 0, len(t.Categories))

		for _, c := range t.Categories {
			if c = discovery.TagKey(c); !blankKey(c) {
				categories = append(categories, c)
			}
		}

		t.Categories = categories
		proposals = append(proposals, t)
	}

	summary := a.Summary
	if summary == "" {
		summary = excerpt(p.Content)
	}

	fetchedAt := p.CreatedAt
	if p.FetchedAt != nil {
		fetchedAt = *p.FetchedAt
	}

	post := domain.Post{
		FetchedAt:    fetchedAt,
		SourceID:     p.SourceID,
		URL:          p.URL,
		Lang:         p.Lang,
		DomainID:     p.DomainID,
		Title:        p.Title,
		ShortContent: summary,
		Content:      p.Content,
		PostedAt:     p.PostedAt,
		Authors:      p.Authors,
		Simhash:      p.Simhash,
	}

	var (
		found    discovery.Found
		inserted domain.Post
		promoted []string
	)

	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if trusted {
			proposed, err := s.Tags.SaveProposals(ctx, tx, p.Lang, proposals)
			if err != nil {
				return err
			}

			for _, k := range proposed {
				if !slices.Contains(tags, k) {
					tags = append(tags, k)
				}
			}
		}

		post.Tags = tags

		post, ok, err := s.Posts.SavePost(ctx, tx, post, p.CreatedAt)
		if err != nil || !ok {
			return err
		}

		if promoted, err = s.Tags.PromoteTags(ctx, tx, post.Tags); err != nil {
			return err
		}

		linked, err := s.Entities.LinkEntities(ctx, tx, post, trusted, p.Content, a.Entities)
		if err != nil {
			return err
		}

		if found, err = discovery.Discover(ctx, tx, post, a.Events, linked); err != nil {
			return err
		}

		inserted = post

		_, err = s.Events.Join(ctx, tx, post, trusted, found.Mentions)

		return err
	})
	if err != nil {
		return domain.Post{}, discovery.Found{}, nil, fmt.Errorf("err save post: %w", err)
	}

	if len(promoted) > 0 {
		l.Info("promoted tags", "keys", promoted)
	}

	for _, e := range found.Unmatched {
		l.Info("dropped mention without a linked entity", "entity", e.Entity, "action", e.Action)
	}

	return inserted, found, rushed, nil
}

func urgent(p domain.RawPost) bool {
	return p.Urgency != nil && *p.Urgency >= urgencyThreshold && p.FetchedAt != nil && time.Since(*p.FetchedAt) < urgencyMaxAge
}

func (s *Service) loadTags(ctx context.Context, lang string) (tagSet, error) {
	classifiable, err := s.Tags.ClassifiableTags(ctx, lang)
	if err != nil {
		return tagSet{}, err
	}

	categories, err := s.Categories.EnabledCategories(ctx)
	if err != nil {
		return tagSet{}, fmt.Errorf("err load categories: %w", err)
	}

	keys, err := s.Tags.TagKeys(ctx)
	if err != nil {
		return tagSet{}, err
	}

	entityKeys, err := s.Entities.PromptKeys(ctx)
	if err != nil {
		return tagSet{}, fmt.Errorf("err load entity keys: %w", err)
	}

	return tagSet{keys: keys, classifiable: classifiable, categories: categories, entityKeys: entityKeys}, nil
}

// A key that normalizes to underscores only names nothing.
func blankKey(key string) bool {
	return strings.Trim(key, "_") == ""
}
