package casework

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
)

func collect(ctx context.Context, reader postgres.CaseReader, r domain.CaseRun, day string) (*domain.CaseSnapshot, error) {
	s := &domain.CaseSnapshot{KnownAt: reader.Known, ValidAt: day, Questions: Questions(r.Request)}
	nodes, err := walk(ctx, reader, r.CompanyID, r.Request.MaxHops, s)
	if err != nil {
		return nil, err
	}
	s.GraphAvailable = len(s.Evidence) > 0
	if r.Request.Mode == "live" {
		s.Limits = append(s.Limits, "search_past_year_only")
	}
	hits := map[string]map[string]bool{}
	saved := map[string]bool{}
	for _, q := range s.Questions {
		if len(q.Terms) == 0 {
			continue
		}
		docs, flags, e := reader.Text(ctx, nodes, q.Terms, r.Request.Languages)
		if e != nil {
			return nil, e
		}
		s.Limits = append(s.Limits, flags...)
		hits[q.Key] = map[string]bool{}
		for _, d := range docs {
			if q.Period != "" && !strings.Contains(d.Content, q.Period[:4]) {
				continue
			}
			if p, ok := passage(d, q.Terms); ok {
				hits[q.Key][p.ID] = true
				if !saved[p.ID] {
					s.Evidence = append(s.Evidence, p)
					saved[p.ID] = true
				}
			}
		}
	}
	collapse(s.Evidence)
	countFields(s.Evidence)
	s.Limits = unique(append([]string{}, s.Limits...))
	for i := range s.Questions {
		q := &s.Questions[i]
		var items []evidence
		for _, e := range s.Evidence {
			if matches(*q, e, r.CompanyID) || hits[q.Key][e.ID] {
				items = append(items, e)
			}
		}
		assess(q, items, r.CompanyID)
		if q.Status == "open" && slices.Contains(s.Limits, "history_unavailable") {
			q.Status = "unavailable"
			q.Gap = "history_unavailable"
		}
	}
	s.Questions = append(s.Questions, followups(*s)...)
	sortQuestions(s.Questions)
	s.AttributionVersion = attributed(s.Evidence)
	if err := Verify(s); err != nil {
		return nil, err
	}
	// Exclude the observation clock so replay and no-progress comparison
	// reflect changes to evidence, not a later poll.
	s.Fingerprint = domain.CaseHash([]any{r.Request, r.CompanyID, r.Policy, s.Evidence, s.Questions, s.Paths, s.Limits})
	return s, nil
}
func cutoffs(req domain.CaseRequest, now time.Time) (time.Time, string) {
	k := now.UTC().Truncate(time.Microsecond)
	if req.KnownAt != "" {
		k, _ = time.Parse(time.RFC3339Nano, req.KnownAt)
	}
	d := req.ValidAt
	if d == "" {
		d = k.Format(time.DateOnly)
	}
	return k, d
}
