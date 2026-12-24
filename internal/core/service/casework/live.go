package casework

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

type Discovery interface {
	Search(context.Context, domain.CaseRun, domain.CaseTask) (string, error)
	Intake(context.Context, domain.CaseRun) (string, error)
}

func stopLive(r *domain.CaseRun, enabled bool, now time.Time) string {
	switch {
	case !enabled:
		return "disabled"
	case !now.Before(r.Deadline):
		return "deadline"
	case r.StopReason != "" && r.StopReason != "collection_error":
		return r.StopReason
	case r.Stalled >= 2:
		return "no_progress"
	case r.Tasks >= r.Request.MaxQueries:
		return "query_limit"
	case r.Round > 3:
		return "round_limit"
	}
	return ""
}
func (s *Service) advance(ctx context.Context, r domain.CaseRun, status, reason string, delay time.Duration, pending int) error {
	now := s.Now()
	tag, e := s.Store.DB.Exec(ctx, `UPDATE case_runs SET status=$3,reason=$4,due=least($5::timestamptz,deadline),
 pending=$6,lease=NULL,retries=0,wait_until=CASE WHEN $3='waiting' THEN coalesce(wait_until,$7::timestamptz+interval '3 minutes') END
 WHERE id=$1 AND generation=$2 AND lease>$7`, r.ID, r.Generation, status, reason, now.Add(delay), pending, now)
	if e == nil && tag.RowsAffected() != 1 {
		return postgres.ErrCaseLease
	}
	return e
}

// A duplicate is ready only when its representative is published. Only the
// ordinary, visible corpus is read by the next collection.
func (s *Service) wait(ctx context.Context, r domain.CaseRun) error {
	var pending int
	var expired bool
	e := s.Store.DB.QueryRow(ctx, `SELECT wait_until<=$2,(SELECT count(DISTINCT u.url) FROM case_run_queries j
 JOIN case_urls u ON u.query_id=j.query_id LEFT JOIN discovery_posts d ON d.url=u.url
 LEFT JOIN raw_posts a ON a.url=u.url LEFT JOIN raw_posts b ON a.status='duplicate' AND b.id=a.duplicate_of
 WHERE j.run_id=r.id AND NOT EXISTS(SELECT FROM posts p WHERE p.url=coalesce(b.url,u.url))
 AND coalesce(b.status,a.status,d.status,'pending') IN ('pending','accepted','extracted'))
 FROM case_runs r WHERE id=$1`, r.ID, s.Now()).Scan(&expired, &pending)
	if e != nil {
		return e
	}
	if pending > 0 && !expired && s.Now().Before(r.Deadline) && s.Live != nil {
		return s.advance(ctx, r, "waiting", r.StopReason, 10*time.Second, pending)
	}
	return s.advance(ctx, r, "collecting", r.StopReason, 0, pending)
}
func (s *Service) research(ctx context.Context, r domain.CaseRun) error {
	if r.Status == "waiting" {
		return s.wait(ctx, r)
	}
	finish := func(reason string) error { return s.advance(ctx, r, "collecting", reason, 0, r.Pending) }
	if s.Live == nil {
		return finish("disabled")
	}
	if !s.Now().Before(r.Deadline) {
		return finish("deadline")
	}
	outcome, e := s.Live.Intake(ctx, r)
	if e != nil {
		return e
	}
	switch outcome {
	case "idle":
	case "filtering", "queued":
		return s.advance(ctx, r, "searching", "", 0, r.Pending)
	case "busy":
		return s.advance(ctx, r, "searching", "", 5*time.Second, r.Pending)
	default:
		return finish(outcome)
	}
	db := s.Store.DB
	rows, e := db.Query(ctx, "SELECT task,j.round,q.status FROM case_run_queries j JOIN case_queries q ON q.id=j.query_id WHERE run_id=$1", r.ID)
	if e != nil {
		return e
	}
	used := map[string]bool{}
	n := 0
	partial := false
	_, e = pgx.CollectRows(rows, func(row pgx.CollectableRow) (bool, error) {
		var key, status string
		var round int
		if err := row.Scan(&key, &round, &status); err != nil {
			return false, err
		}
		used[key] = true
		if round == r.Round {
			n++
		}
		if status == "unknown" || status == "partial" {
			partial = true
		}
		return true, nil
	})
	if e != nil {
		return e
	}
	if n >= 2 || len(used) >= r.Request.MaxQueries || partial {
		reason := ""
		if partial {
			reason = "provider_incomplete"
		}
		return s.advance(ctx, r, "waiting", reason, 0, r.Pending)
	}
	rows, e = db.Query(ctx, `SELECT data->>'key' FROM case_questions WHERE run_id=$1 AND round=$2
 AND data->>'status' NOT IN ('supported','deferred') ORDER BY ordinal`, r.ID, r.Round)
	if e != nil {
		return e
	}
	gaps, e := pgx.CollectRows(rows, pgx.RowTo[string])
	if e != nil {
		return e
	}
	var topics []string
	for _, g := range gaps {
		key := ""
		switch {
		case strings.HasPrefix(g, "due-") || g == "transactions":
			key = "outcome"
		case strings.HasSuffix(g, "-challenge") || g == "risks":
			key = "challenge"
		case g == "ownership":
			key = "ownership"
		case g == "contracts":
			key = "contracts"
		case g == "competitors" || g == "size":
			key = "market"
		case g == "calendar" || g == "drivers":
			key = "reports"
		}
		if key != "" && !slices.Contains(topics, key) {
			topics = append(topics, key)
		}
	}
	for _, k := range topics {
		for _, lang := range r.Request.Languages {
			if used[k+"/"+lang] {
				continue
			}
			result, err := s.Live.Search(ctx, r, domain.CaseTask{Key: k, Lang: lang, Window: "py"})
			if err != nil {
				return err
			}
			switch result {
			case "saved":
				return s.advance(ctx, r, "searching", "", 0, r.Pending)
			case "busy":
				return s.advance(ctx, r, "searching", "", 10*time.Second, r.Pending)
			default:
				return finish(result)
			}
		}
	}
	reason := "no_safe_query"
	if len(gaps) == 0 {
		reason = "resolved"
	}
	return s.advance(ctx, r, "waiting", reason, 0, r.Pending)
}
