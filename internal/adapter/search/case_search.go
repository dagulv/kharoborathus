package discovery

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/port"
	"github.com/jackc/pgx/v5"
)

type CaseSearch struct {
	Store      *Store
	Brave      Searcher
	Classifier port.Classifier
	Now        func() time.Time
}

var publicName = regexp.MustCompile(`^[\pL\pN][\pL\pN &.,'()-]{0,95}$`)
var caseTerms = map[string][2]string{
	"challenge": {"risks denial cancellation", "risker förnekar avbrutet"},
	"outcome":   {"acquisition completed cancelled", "förvärv slutfört avbrutet"},
	"contracts": {"customer supplier agreement", "kund leverantör avtal"},
	"market":    {"competition market size", "konkurrens marknadsstorlek"},
	"reports":   {"annual report guidance", "årsredovisning prognos"},
	"ownership": {"ownership changes voting rights", "ägarförändringar rösträtt"},
}
var silent = slog.New(slog.DiscardHandler)

const caseSeed = `SELECT e.name,p.id::text,d.base_url FROM case_runs r JOIN entities e ON e.id=r.company
 JOIN post_entities pe ON pe.entity=e.key JOIN public_posts p ON p.id=pe.post_id
 JOIN sources s ON s.id=p.source_id JOIN domains d ON d.id=p.domain_id
 WHERE r.id=$1 AND r.generation=$2 AND r.lease>$3 AND r.deadline>$3 AND r.status='searching'
 AND e.enabled AND e.kind='company' AND (e.status='active' OR e.focus) AND s.enabled AND s.status='active'
 AND EXISTS(SELECT FROM ingestion_control WHERE NOT paused)
 ORDER BY p.created_at DESC,p.id LIMIT 1`

type seedInfo struct{ name, post, base string }

func readSeed(row pgx.Row) (s seedInfo, err error) {
	err = row.Scan(&s.name, &s.post, &s.base)
	if err == nil && !publicName.MatchString(s.name) {
		err = pgx.ErrNoRows
	}
	return
}
func (c CaseSearch) ready(ctx context.Context, provider string) (bool, error) {
	var ok bool
	err := c.Store.db.QueryRow(ctx, `SELECT coalesce(u.attempts,0)<l.daily_limit AND coalesce(u.estimated_micros,0)+
 CASE WHEN l.provider='brave' THEN 5000 ELSE 50000 END <= l.budget_micros
 FROM provider_limits l LEFT JOIN provider_usage u ON u.provider=l.provider AND u.day=(now() AT TIME ZONE 'UTC')::date WHERE l.provider=$1`, provider).Scan(&ok)
	return ok, err
}

// The session lock covers reservation and Brave dispatch. A committed
// reservation with no response after the lock is lost is never reissued.
func (c CaseSearch) Search(ctx context.Context, r domain.CaseRun, t domain.CaseTask) (string, error) {
	terms, ok := caseTerms[t.Key]
	if !ok || (t.Lang != "sv" && t.Lang != "en") || t.Window != "py" {
		return "unsafe_query", nil
	}
	outcome := "busy"
	_, err := c.Store.db.Exclusive(ctx, "search", func() (bool, error) {
		now := c.Now()
		seed, e := readSeed(c.Store.db.QueryRow(ctx, caseSeed, r.ID, r.Generation, now))
		if errors.Is(e, pgx.ErrNoRows) {
			outcome = "blocked"
			return false, nil
		}
		if e != nil {
			return false, e
		}
		word := terms[0]
		if t.Lang == "sv" {
			word = terms[1]
		}
		q := Query{Q: seed.name + " " + word, Lang: t.Lang, Freshness: t.Window}
		fp := domain.CaseHash([]any{r.CompanyID, q})
		var id, status string
		e = c.Store.db.QueryRow(ctx, "SELECT id,status FROM case_queries WHERE fingerprint=$1 AND created_at>$2::timestamptz-interval '24 hours' ORDER BY created_at DESC LIMIT 1", fp, now).Scan(&id, &status)
		fresh := errors.Is(e, pgx.ErrNoRows)
		if !fresh && e != nil {
			return false, e
		}
		if fresh {
			work, e := c.Store.ListUnfinished(ctx, dedupeWindow, 1, false)
			if e != nil || len(work) > 0 {
				return false, e
			}
			pending, e := c.Store.PendingResults(ctx, dedupeWindow)
			if e != nil || pending >= maxPendingResults {
				return false, e
			}
			n, e := c.Store.SearchesLastDay(ctx)
			if e != nil {
				return false, e
			}
			var used int
			if e = c.Store.db.QueryRow(ctx, "SELECT count(*) FROM case_attempts WHERE kind='brave' AND reserved_at>now()-interval '1 day'").Scan(&used); e != nil {
				return false, e
			}
			if used >= 10 || n >= dailySearchBudget {
				outcome = "budget"
				return false, nil
			}
			for _, provider := range []string{"brave", "jev"} {
				ok, e := c.ready(ctx, provider)
				if e != nil || !ok {
					outcome = "budget"
					return false, e
				}
			}
		}
		e = pgx.BeginFunc(ctx, c.Store.db, func(tx pgx.Tx) error {
			var limit int
			if e := tx.QueryRow(ctx, `SELECT count(*) FROM case_run_queries WHERE run_id=$1`, r.ID).Scan(&limit); e != nil {
				return e
			}
			if limit >= r.Request.MaxQueries {
				return pgx.ErrNoRows
			}
			var locked string
			if e := tx.QueryRow(ctx, `SELECT id FROM case_runs WHERE id=$1 AND generation=$2 AND lease>$3 AND status='searching' AND deadline>$3 FOR UPDATE`, r.ID, r.Generation, c.Now()).Scan(&locked); e != nil {
				return e
			}
			latest, err := readSeed(tx.QueryRow(ctx, caseSeed, r.ID, r.Generation, c.Now()))
			if err != nil {
				return err
			}
			if latest.name != seed.name {
				return pgx.ErrNoRows
			}
			if fresh {
				if e := tx.QueryRow(ctx, "INSERT INTO case_queries(fingerprint,created_at) VALUES($1,$2) RETURNING id", fp, now).Scan(&id); e != nil {
					return e
				}
				if _, e := tx.Exec(ctx, "INSERT INTO case_attempts VALUES($1,$2,'brave',0,$3)", id, r.ID, now); e != nil {
					return e
				}
			} else if status == "reserved" {
				if _, e := tx.Exec(ctx, "UPDATE case_queries SET status='unknown' WHERE id=$1", id); e != nil {
					return e
				}
			}
			tag, e := tx.Exec(ctx, "INSERT INTO case_run_queries VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING", r.ID, id, r.Round, t.Key+"/"+t.Lang)
			if e == nil && tag.RowsAffected() == 0 {
				return pgx.ErrNoRows
			}
			return e
		})
		if errors.Is(e, pgx.ErrNoRows) {
			outcome = "blocked"
			return false, nil
		}
		if e != nil {
			return false, e
		}
		outcome = "saved"
		if !fresh {
			return true, nil
		}
		results, err := c.Brave.Search(ctx, silent, q)
		status = "searched"
		if err != nil {
			status = "unknown"
			results = nil
		}
		if len(results) > 5 {
			results = results[:5]
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, e = c.Store.db.Exec(cleanup, "UPDATE case_queries SET status=$2,results=$3 WHERE id=$1", id, status, results)
		return true, e
	})
	return outcome, err
}
