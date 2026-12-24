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

const maxProposals = 5
const urgencyThreshold = 0.8
const peakCap = 200
const urgencyMaxAge = 6 * time.Hour

func urgent(p domain.RawPost) bool {
	return p.Urgency != nil && *p.Urgency >= urgencyThreshold && p.FetchedAt != nil && time.Since(*p.FetchedAt) < urgencyMaxAge
}

type Service struct {
	GraphExtraction bool
	DB              *database.Database
	RawPosts        *postgres.RawPostStore
	Posts           *postgres.PostStore
	Tags            *postgres.TagStore
	Categories      *postgres.CategoryStore
	Entities        *postgres.EntityStore
	LLM             port.LLM
	// Nil when Jev is not configured. Posts then get proposed keys only.
	Classifier port.Classifier
	// Third-party requests and pipeline steps, one row each in the logs table.
	Calls *slog.Logger

	tags tagCache
}

// DeepSeek reflects the output type into its tool schema. Keep graph fields
// out of both the schema and the prompt when extraction is disabled.
type answer struct {
	ordinaryAnswer
	Relations []domain.ExtractedRelation `json:"relations"`
}

type ordinaryAnswer struct {
	Summary  string                     `json:"summary"`
	Tags     []postgres.Proposal        `json:"tags"`
	Events   []discovery.Mention        `json:"events"`
	Entities []postgres.ExtractedEntity `json:"entities"`
}

// Enrich processes a claimed revision. Only the current owner can publish or retry it.
func (s *Service) Enrich(ctx context.Context, l *slog.Logger, p domain.RawPost) error {
	if p.Status != domain.StatusAccepted {
		return nil
	}
	peak := !s.LLM.Schedule().Active(time.Now())
	post, err := s.enrich(ctx, l, p, &peak)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if !errors.Is(err, port.ErrPeakHours) {
			domain.LogStep(ctx, s.callsFor(p.ID, domain.StepEnrich), domain.OutcomeError, err.Error(), nil, nil)
		}
		return err
	}
	if post.ID != "" {
		out := map[string]any{
			"postId": post.ID, "tags": post.Tags, "summary": post.ShortContent,
		}
		if peak {
			out["peak"] = true
			out["urgency"] = *p.Urgency
		}
		domain.LogStep(ctx, s.callsFor(p.ID, domain.StepEnrich), domain.OutcomePassed, "", nil, out)
	}
	return nil
}

func (s *Service) callsFor(rawPostID, step string) *slog.Logger {
	return s.Calls.With("raw_post_id", rawPostID, "step", step)
}

// post has no id when enrich skipped the raw post.
func (s *Service) enrich(ctx context.Context, l *slog.Logger, p domain.RawPost, peak *bool) (domain.Post, error) {
	if *peak && !urgent(p) {
		return domain.Post{}, port.ErrPeakHours
	}
	l = l.With("raw_post_id", p.ID, "url", p.URL)
	calls := s.callsFor(p.ID, domain.StepEnrich)

	set, err := s.tags.get(ctx, p.Lang, s.loadTags)
	if err != nil {
		return domain.Post{}, err
	}

	classifiable := set.classifiable

	var tags []string

	// Before DeepSeek, so a Jev outage never wastes a paid call.
	if s.Classifier != nil {
		if tags, err = jevTags(ctx, s.Classifier, calls, p.Lang, p.Title, p.Content, set.categories, classifiable); err != nil {
			return domain.Post{}, err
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

	fetchedAt := p.CreatedAt
	if p.FetchedAt != nil {
		fetchedAt = *p.FetchedAt
	}

	post := domain.Post{
		FetchedAt: fetchedAt,
		SourceID:  p.SourceID,
		URL:       p.URL,
		Lang:      p.Lang,
		DomainID:  p.DomainID,
		Title:     p.Title,
		Content:   p.Content,
		PostedAt:  p.PostedAt,
		Authors:   p.Authors,
		Simhash:   p.Simhash,
	}

	system, prompt, err := promptsFor(post, set.keys, quality, categoryKeys, set.entityKeys, s.GraphExtraction)
	if err != nil {
		return domain.Post{}, err
	}

	*peak = *peak && !s.LLM.Schedule().Active(time.Now())
	if *peak {
		claimed, err := s.RawPosts.ClaimPeakSlot(ctx, p, peakCap)
		if err != nil {
			return domain.Post{}, err
		}
		if !claimed {
			domain.LogStep(ctx, calls, domain.OutcomeStopped, "cap reached", nil, nil)
			return domain.Post{}, port.ErrPeakHours
		}
	}
	temp := 0.2

	var a answer

	var out any = &a.ordinaryAnswer
	if s.GraphExtraction {
		out = &a
	}
	if err := s.LLM.Unmarshal(ctx, calls, port.Request{System: system, Prompt: prompt, Temperature: &temp, Peak: *peak}, out); err != nil {
		return domain.Post{}, fmt.Errorf("err enrich answer: %w", err)
	}

	if !s.GraphExtraction {
		a.Entities = slices.DeleteFunc(a.Entities, func(e postgres.ExtractedEntity) bool {
			return strings.EqualFold(strings.TrimSpace(e.Kind), domain.PersonKind)
		})
	}
	trusted, err := s.Posts.Trusted(ctx, p.SourceID)
	if err != nil {
		return domain.Post{}, err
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

	post.ShortContent = summary

	var (
		inserted domain.Post
		promoted []string
	)

	publish := func(tx pgx.Tx) error {
		inserted, promoted = domain.Post{}, nil
		tags := slices.Clone(tags)

		current, err := s.RawPosts.MarkPublished(ctx, tx, p)
		if err != nil || !current {
			return err
		}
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

		post, ok, err := s.Posts.SavePost(ctx, tx, post, p.Revision)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("revision %d already stored", p.Revision)
		}

		if promoted, err = s.Tags.PromoteTags(ctx, tx, post.Tags); err != nil {
			return err
		}

		linked, claims, err := s.Entities.LinkGraph(ctx, tx, post, trusted, p.Content, a.Entities, a.Relations)
		if err != nil {
			return err
		}

		if err := postgres.WriteEdges(ctx, tx, post, p.Revision, trusted, claims); err != nil {
			return err
		}
		inserted = post
		return discovery.QueuePost(ctx, tx, post.ID, p.ID, a.Events, linked)
	}
	// Only retry the transaction. Reuse the classifier and model answers.
	for range 3 {
		err = pgx.BeginFunc(ctx, s.DB, publish)
		if !errors.Is(err, postgres.ErrGraphRetry) {
			break
		}
	}
	if err != nil {
		return domain.Post{}, fmt.Errorf("err save post: %w", err)
	}

	if len(promoted) > 0 {
		l.Info("promoted tags", "keys", promoted)
	}

	return inserted, nil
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
