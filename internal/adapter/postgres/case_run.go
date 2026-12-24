package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
)

type CaseStore struct{ DB *database.Database }

var ErrCaseConflict = errors.New("case request conflict")
var ErrCaseLease = errors.New("case claim expired")

func (s CaseStore) Enqueue(ctx context.Context, key string, req domain.CaseRequest, now time.Time) (string, error) {
	var id, fp string
	hash := domain.CaseHash(req)
	err := s.DB.QueryRow(ctx, `INSERT INTO case_runs(idem,fingerprint,company,request,policy,created_at,due,deadline)
 SELECT $1,$2,id,$3,$4,$5,$5,$5::timestamptz+interval '15 minutes' FROM entities WHERE key=$6 AND enabled AND kind='company'
 ON CONFLICT(idem) DO UPDATE SET idem=excluded.idem RETURNING id,fingerprint`, key, hash, req, domain.CasePolicy, now, req.Company).Scan(&id, &fp)
	if err == nil && fp != hash {
		return "", ErrCaseConflict
	}
	return id, err
}

const caseSelect = `SELECT r.id::text,r.company::text,r.request,r.status,r.reason,r.policy,r.created_at,r.deadline,r.generation,r.round,r.stalled,r.pending,
 (SELECT count(*) FROM case_run_queries WHERE run_id=r.id),
 (SELECT count(*) FROM case_attempts WHERE run_id=r.id AND kind='brave'),
 (SELECT count(*) FROM case_attempts WHERE run_id=r.id AND kind='jev') FROM case_runs r WHERE r.id=$1`

func CaseGet(ctx context.Context, tx pgx.Tx, id string) (r domain.CaseRun, err error) {
	err = tx.QueryRow(ctx, caseSelect, id).Scan(&r.ID, &r.CompanyID, &r.Request, &r.Status, &r.StopReason, &r.Policy, &r.CreatedAt, &r.Deadline, &r.Generation, &r.Round, &r.Stalled, &r.Pending, &r.Tasks, &r.Attempts, &r.FilterCalls)
	return
}
func (s CaseStore) Cancel(ctx context.Context, id string) error {
	tag, e := s.DB.Exec(ctx, `UPDATE case_runs SET status='cancelled',reason='cancelled',generation=generation+1,lease=NULL WHERE id=$1 AND status NOT IN ('cancelled','finished','failed')`, id)
	if e == nil && tag.RowsAffected() == 0 {
		var i int
		e = s.DB.QueryRow(ctx, "SELECT 1 FROM case_runs WHERE id=$1", id).Scan(&i)
	}
	return e
}
func (s CaseStore) Claim(ctx context.Context, now time.Time) (r domain.CaseRun, err error) {
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `UPDATE case_runs SET generation=generation+1, lease=$1::timestamptz+interval '2 minutes',
 status=CASE WHEN status='queued' THEN 'collecting' ELSE status END
 WHERE id=(SELECT id FROM case_runs WHERE status IN ('queued','collecting','waiting','searching') AND due<=$1 AND (lease IS NULL OR lease<=$1)
 ORDER BY due,id FOR UPDATE SKIP LOCKED LIMIT 1) RETURNING id`, now).Scan(&id); err != nil {
			return err
		}
		var e error
		r, e = CaseGet(ctx, tx, id)
		return e
	})
	return
}
func (s CaseStore) Fail(ctx context.Context, r domain.CaseRun, now time.Time) error {
	_, e := s.DB.Exec(ctx, `UPDATE case_runs SET retries=retries+1,lease=NULL,due=$3::timestamptz+interval '5 seconds'*(retries+1),
 status=CASE WHEN retries>=2 THEN 'failed' ELSE status END, reason='collection_error'
 WHERE id=$1 AND generation=$2 AND lease>$3`, r.ID, r.Generation, now)
	return e
}
func CaseSave(ctx context.Context, tx pgx.Tx, r domain.CaseRun, now time.Time, progress string) error {
	s := r.Result
	tag, e := tx.Exec(ctx, `UPDATE case_runs SET lease=NULL,round=$4,known_at=$5,status=$6,reason=$7,stalled=$8,due=$3,retries=0
 WHERE id=$1 AND generation=$2 AND lease>$3 AND status='collecting'`, r.ID, r.Generation, now, r.Round, s.KnownAt, r.Status, r.StopReason, r.Stalled)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return ErrCaseLease
	}
	b := &pgx.Batch{}
	b.Queue("INSERT INTO case_rounds VALUES($1,$2,$3,$4::text::date,$5,$6,$7,$8)", r.ID, r.Round, s.KnownAt, s.ValidAt, s.Fingerprint, progress, s.AttributionVersion, s.Limits)
	for i, v := range s.Evidence {
		v.Quote = ""
		b.Queue("INSERT INTO case_evidence VALUES($1,$2,$3,$4,$5)", r.ID, r.Round, v.ID, i, v)
	}
	for i, q := range s.Questions {
		b.Queue("INSERT INTO case_questions VALUES($1,$2,$3,$4,$5)", r.ID, r.Round, q.Key, i, q)
		for _, id := range q.EvidenceIDs {
			b.Queue("INSERT INTO case_question_evidence VALUES($1,$2,$3,$4)", r.ID, r.Round, q.Key, id)
		}
	}
	for i, p := range s.Paths {
		b.Queue("INSERT INTO case_paths VALUES($1,$2,$3,$4)", r.ID, r.Round, i, p)
	}
	return tx.SendBatch(ctx, b).Close()
}

// ExpireCaseCache removes raw provider payloads, retaining attempt accounting.
// Do not discard work still owned by an eligible waiter.
func (s CaseStore) ExpireCaseCache(ctx context.Context, now time.Time) error {
	_, err := s.DB.Exec(ctx, `UPDATE case_queries q SET results=NULL,filters='{}'
 WHERE q.created_at < $1::timestamptz-interval '24 hours' AND (results IS NOT NULL OR filters<>'{}')
 AND NOT EXISTS(SELECT FROM case_run_queries j JOIN case_runs r ON r.id=j.run_id
 WHERE j.query_id=q.id AND r.status IN ('collecting','waiting','searching') AND r.deadline>$1)`, now)
	return err
}
