package source

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
)

const (
	articleThreshold = 0.8
	maxArticleState  = 60_000
)

var judgeQuestions = map[string]port.NoulQuestion{
	"article": {
		Instructions: "Does this page have substantive content of its own, like a news article, blog post, report, analysis or essay?",
		Criteria: &port.NoulCriteria{
			True:  "It makes specific points about a named subject, with concrete details, examples, findings or a conclusion.",
			False: "It is a listing, index, category, product, login or error page, or its text is too thin or generic to say anything specific.",
		},
	},
	"urgent": {
		Instructions: "Is this news a reader would need within the hour: a new event, decision, result or announcement, published while it is still unfolding?",
		Criteria: &port.NoulCriteria{
			True:  "A fresh report of something that just happened or was just announced.",
			False: "Analysis, opinion, background, guides, features, or coverage of something days old.",
		},
	},
}

func judge(ctx context.Context, c port.Classifier, calls *slog.Logger, title, markdown string) (article, urgency float64, err error) {
	if r := []rune(markdown); len(r) > maxArticleState {
		markdown = string(r[:maxArticleState])
	}

	scores, err := c.Noul(ctx, calls, map[string]string{"title": title, "article": markdown}, judgeQuestions)
	if err != nil {
		return 0, 0, fmt.Errorf("err classify article: %w", err)
	}

	return scores["article"], scores["urgent"], nil
}

// A classifier error schedules a retry instead of a rejection.
func (s *Service) checkQuality(ctx context.Context, l *slog.Logger, p domain.RawPost) (domain.RawPost, error) {
	originalID, duplicate, err := s.RawPostStore.FindDuplicate(ctx, p)
	if err != nil {
		return p, err
	}

	p.DuplicateOf = nil
	if duplicate {
		p.DuplicateOf = &originalID
	}

	dupIn, dupOut := map[string]any{"simhash": p.Simhash}, map[string]any{"duplicate": duplicate, "duplicateOf": p.DuplicateOf}

	if duplicate {
		s.step(ctx, p.ID, domain.StepDuplicateCheck, domain.OutcomeStopped, "near duplicate of an earlier post", dupIn, dupOut)
		p.Status = domain.StatusDuplicate
		return p, nil
	}

	s.step(ctx, p.ID, domain.StepDuplicateCheck, domain.OutcomePassed, "", dupIn, dupOut)

	if p.Override {
		s.step(ctx, p.ID, domain.StepQualityCheck, domain.OutcomePassed, "manual override", nil, nil)
		p.Status = domain.StatusAccepted
		return p, nil
	}

	if s.Classifier == nil {
		if p.DiscoveryPostID != "" {
			return p, port.ErrUnavailable
		}
		s.step(ctx, p.ID, domain.StepQualityCheck, domain.OutcomePassed, "quality check off", nil, nil)
		p.Status = domain.StatusAccepted
		return p, nil
	}

	input := map[string]any{"title": p.Title, "contentChars": len([]rune(p.Content))}

	score, urgency, err := judge(ctx, s.Classifier, s.callsFor(p.ID, domain.StepQualityCheck), p.Title, p.Content)
	if err != nil {
		l.Warn("check quality", "source", p.SourceID, "url", p.URL, "err", err)
		s.step(ctx, p.ID, domain.StepQualityCheck, domain.OutcomeError, err.Error(), input, nil)
		return p, err
	}

	p.Urgency = &urgency
	output := map[string]any{"score": score, "threshold": articleThreshold, "urgency": urgency}

	if score < articleThreshold {
		s.step(ctx, p.ID, domain.StepQualityCheck, domain.OutcomeStopped, fmt.Sprintf("score %.2f, needs %.2f", score, articleThreshold), input, output)
		p.Status = domain.StatusRejected
		return p, nil
	}

	s.step(ctx, p.ID, domain.StepQualityCheck, domain.OutcomePassed, "", input, output)
	p.Status = domain.StatusAccepted

	return p, nil
}

func (s *Service) evaluate(ctx context.Context, l *slog.Logger, p domain.RawPost) error {
	p, err := s.checkQuality(ctx, l, p)
	if err != nil {
		return err
	}
	status, err := s.RawPostStore.FinishQuality(ctx, p)
	if err == nil && status != p.Status {
		s.step(ctx, p.ID, domain.StepDuplicateCheck, domain.OutcomeStopped, "another copy was accepted during classification", nil, nil)
	}
	return err
}
