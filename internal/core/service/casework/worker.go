package casework

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/dagulv/kharoborathus/internal/adapter/postgres"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

type Service struct {
	Live  Discovery
	Store postgres.CaseStore
	Now   func() time.Time
}

var idem = regexp.MustCompile(`^[!-~]{1,128}$`)

func (s *Service) Enqueue(ctx context.Context, key string, r domain.CaseRequest) (string, error) {
	if !idem.MatchString(key) {
		return "", ErrInput
	}
	if r.Mode == "live" && s.Live == nil {
		return "", postgres.ErrCaseConflict
	}
	return s.Store.Enqueue(ctx, key, r, s.Now().UTC())
}
func (s *Service) Next(ctx context.Context) (bool, error) {
	r, err := s.Store.Claim(ctx, s.Now())
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if r.Status == "searching" || r.Status == "waiting" {
		err = s.research(ctx, r)
	} else {
		err = s.collectRound(ctx, &r)
	}
	if err != nil && !errors.Is(err, postgres.ErrCaseLease) {
		if e := s.Store.Fail(ctx, r, s.Now()); e != nil {
			return false, e
		}
	}
	return true, err
}
func (s *Service) snapshot(ctx context.Context, f func(context.Context, pgx.Tx) error) error {
	c, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return pgx.BeginTxFunc(c, s.Store.DB, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if _, e := tx.Exec(c, "SET LOCAL statement_timeout='5s'"); e != nil {
			return e
		}
		return f(c, tx)
	})
}
func eligible(ctx context.Context, tx pgx.Tx, r domain.CaseRun) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM entities WHERE id=$1 AND key=$2 AND kind='company' AND enabled)", r.CompanyID, r.Request.Company).Scan(&ok)
	return ok, err
}
func (s *Service) collectRound(ctx context.Context, r *domain.CaseRun) error {
	return s.snapshot(ctx, func(ctx context.Context, tx pgx.Tx) error {
		ok, e := eligible(ctx, tx, *r)
		if e != nil {
			return e
		}
		if !ok {
			return pgx.ErrNoRows
		}
		known, day := cutoffs(r.Request, s.Now())
		r.Result, e = collect(ctx, postgres.CaseReader{Tx: tx, Known: known}, *r, day)
		if e != nil {
			return e
		}
		r.Round++
		r.Status = "finished"
		if r.Request.Mode == "local" {
			r.StopReason = "local_only"
		} else {
			if r.Round > 1 {
				var previous string
				if err := tx.QueryRow(ctx, "SELECT progress FROM case_rounds WHERE run_id=$1 AND round=$2", r.ID, r.Round-1).Scan(&previous); err != nil {
					return err
				}
				if previous == progress(r.Result) {
					r.Stalled++
				} else {
					r.Stalled = 0
				}
			}
			r.StopReason = stopLive(r, s.Live != nil, s.Now())
			if r.StopReason == "" {
				r.Status = "searching"
			}
		}
		return postgres.CaseSave(ctx, tx, *r, s.Now(), progress(r.Result))
	})
}

// Rebuild from authoritative rows on every read. Only an identical manifest
// may hydrate the saved references, including on a second or filtered page.
func (s *Service) Read(ctx context.Context, id string) (r domain.CaseRun, err error) {
	err = s.snapshot(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var e error
		r, e = postgres.CaseGet(ctx, tx, id)
		if e != nil {
			return e
		}
		ok, e := eligible(ctx, tx, r)
		if e != nil {
			return e
		}
		if !ok {
			return pgx.ErrNoRows
		}
		if e = tx.QueryRow(ctx, "SELECT ARRAY(SELECT known_at FROM case_rounds WHERE run_id=$1 ORDER BY round)", id).Scan(&r.Rounds); e != nil {
			return e
		}
		if r.Status != "finished" {
			return nil
		}
		var known time.Time
		var day, hash string
		if e = tx.QueryRow(ctx, "SELECT known_at,valid_at::text,manifest FROM case_rounds WHERE run_id=$1 AND round=$2", id, r.Round).Scan(&known, &day, &hash); e != nil {
			return e
		}
		prior, e := collect(ctx, postgres.CaseReader{Tx: tx, Known: known}, r, day)
		if e != nil {
			return e
		}
		if prior.Fingerprint == hash && r.Request.KnownAt == "" {
			k, d := cutoffs(r.Request, s.Now())
			current, e := collect(ctx, postgres.CaseReader{Tx: tx, Known: k}, r, d)
			if e != nil {
				return e
			}
			if current.Fingerprint != hash {
				hash = ""
			}
		}
		if prior.Fingerprint != hash || r.Policy != domain.CasePolicy {
			r.Status = "redacted"
			r.StopReason = "refresh_required"
			return nil
		}
		r.Result = prior
		return nil
	})
	return
}
