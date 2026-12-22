package source

import (
	"context"
	"log/slog"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
)

const (
	articleThreshold = 0.8
	maxArticleState  = 60_000
)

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

	primary, err := s.verifiedPrimary(ctx, p)
	if err != nil {
		return p, err
	}
	state := qualityState(p)
	input := map[string]any{
		"contentChars":    len([]rune(p.Content)),
		"version":         qualityVersion,
		"verifiedPrimary": primary,
	}
	for key, value := range state {
		if key != "article" {
			input[key] = value
		}
	}
	scores, err := judge(ctx, s.Classifier, s.callsFor(p.ID, domain.StepQualityCheck), state)
	if err != nil {
		l.Warn("check quality", "source", p.SourceID, "url", p.URL, "err", err)
		s.step(ctx, p.ID, domain.StepQualityCheck, domain.OutcomeError, err.Error(), input, nil)
		return p, err
	}

	urgency := scores["urgent"]
	p.Urgency = &urgency
	path, reason := scores.decide(primary)
	output := map[string]any{
		"score": scores["article"], "threshold": articleThreshold, "urgency": urgency,
		"scores": scores, "path": path, "version": qualityVersion,
	}

	if path == "analysis" {
		output["analysisRule"] = scores.analysisRule()
	}
	if path == "" {
		s.step(ctx, p.ID, domain.StepQualityCheck, domain.OutcomeStopped, reason, input, output)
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
