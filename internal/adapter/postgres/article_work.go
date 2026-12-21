package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

// The timestamp controls eligibility. Each lease gets a fresh write token.
func (s *RawPostStore) ClaimWork(ctx context.Context, status string) (domain.RawPost, bool, error) {
	p, err := scanRawPost(s.db.QueryRow(ctx, `
		UPDATE raw_posts SET claim_id = claim_id + 1, next_attempt_at = now() + interval '10 minutes'
		WHERE id = (
			SELECT id FROM raw_posts
			WHERE status = $1 AND status IN ('pending', 'accepted', 'extracted')
				AND (status = 'pending' OR content IS NOT NULL) AND next_attempt_at <= now()
			ORDER BY next_attempt_at, id LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		RETURNING `+rawPostColumns, status), domain.RawPost{})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.RawPost{}, false, nil
	}
	return p, err == nil, err
}

// Provider outages defer work without consuming an article retry.
func (s *RawPostStore) Retry(ctx context.Context, p domain.RawPost, cause error, count bool) error {
	_, err := s.db.Exec(ctx, `
		UPDATE raw_posts SET claim_id = claim_id + 1, last_error = $5,
			next_attempt_at = now() + make_interval(mins => CASE WHEN $6 THEN 1 << least(retry_count, 6) ELSE 1 END),
			retry_count = retry_count + CASE WHEN $6 THEN 1 ELSE 0 END,
			status = CASE WHEN $6 AND retry_count >= 9 THEN 'failed' ELSE status END
		WHERE id = $1 AND revision = $2 AND status = $3 AND claim_id = $4
		`, p.ID, p.Revision, p.Status, p.ClaimID, cause.Error(), count)
	return err
}

func (s *RawPostStore) Stop(ctx context.Context, p domain.RawPost, status, reason string) error {
	_, err := s.db.Exec(ctx, `
		UPDATE raw_posts SET status = $3, last_error = $4, content = NULL
		WHERE id = $1 AND revision = $2 AND status = 'pending' AND claim_id = $5
		`, p.ID, p.Revision, status, reason, p.ClaimID)
	return err
}

func (s *RawPostStore) HasDuplicate(ctx context.Context, p domain.RawPost) (bool, error) {
	id, err := representative(ctx, s.db, p)
	return id != "", err
}

func representative(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, p domain.RawPost) (string, error) {
	if p.Simhash == nil {
		return "", nil
	}
	var id string
	err := q.QueryRow(ctx, `
		SELECT id FROM raw_posts
		WHERE id <> $1 AND status IN ('accepted', 'published')
			AND revision_at > now() - make_interval(days => $2)
			AND bit_count((simhash # $3::bigint)::bit(64)) <= $4
		ORDER BY revision_at, id LIMIT 1 FOR SHARE
		`, p.ID, duplicateWindowDays, *p.Simhash, maxDuplicateDistance).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// Two simultaneous approvals must not both become representatives. Serialize only
// the final database check and write, never the classifier call.
func (s *RawPostStore) FinishQuality(ctx context.Context, p domain.RawPost) (string, error) {
	status := p.Status
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var parent string
		if p.Simhash != nil && (status == domain.StatusAccepted || status == domain.StatusDuplicate) {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('raw_posts/accept'))`); err != nil {
				return err
			}
			var err error
			parent, err = representative(ctx, tx, p)
			if err != nil {
				return err
			}
			if parent != "" {
				status = domain.StatusDuplicate
			} else if status == domain.StatusDuplicate {
				return fmt.Errorf("duplicate representative changed for %s", p.ID)
			}
		}
		tag, err := tx.Exec(ctx, `
			UPDATE raw_posts
			SET status = $4, urgency = $6, duplicate_of = NULLIF($5, '')::uuid, retry_count = 0,
				last_error = NULL, next_attempt_at = now()
			WHERE id = $1 AND revision = $2 AND claim_id = $3 AND status = 'extracted'
			`, p.ID, p.Revision, p.ClaimID, status, parent, p.Urgency)
		if err == nil && tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		if err == nil && parent != "" {
			return recordDuplicate(ctx, tx, p.ID)
		}
		return err
	})
	return status, err
}

// MarkPublished fences all publication writes in the caller's transaction.
func (s *RawPostStore) MarkPublished(ctx context.Context, tx pgx.Tx, p domain.RawPost) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE raw_posts SET status = 'published', retry_count = 0, last_error = NULL
		WHERE id = $1 AND revision = $2 AND claim_id = $3 AND status = 'accepted'
		`, p.ID, p.Revision, p.ClaimID)
	return tag.RowsAffected() == 1, err
}

func (s *RawPostStore) FindDuplicate(ctx context.Context, p domain.RawPost) (string, bool, error) {
	id, err := representative(ctx, s.db, p)
	return id, id != "", err
}

// Check the cap before classification. ClaimPeakSlot serializes the final reservation.
func (s *RawPostStore) ClaimUrgent(ctx context.Context, age time.Duration, threshold float64, limit int) (domain.RawPost, bool, error) {
	p, err := scanRawPost(s.db.QueryRow(ctx, `
 UPDATE raw_posts SET claim_id=claim_id+1,next_attempt_at=now()+interval '10 minutes'
 WHERE id=(SELECT id FROM raw_posts
 WHERE status='accepted' AND content IS NOT NULL AND next_attempt_at<=now()
 AND urgency >= $1::real AND fetched_at>now()-$2::interval
 AND (rushed_at>=date_trunc('day',now(),'UTC') OR
 (SELECT count(*) FROM raw_posts WHERE rushed_at>=date_trunc('day',now(),'UTC')) < $3)
 ORDER BY retry_count,fetched_at DESC,id LIMIT 1 FOR UPDATE SKIP LOCKED)
 RETURNING `+rawPostColumns, threshold, age, limit), domain.RawPost{})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.RawPost{}, false, nil
	}
	return p, err == nil, err
}
