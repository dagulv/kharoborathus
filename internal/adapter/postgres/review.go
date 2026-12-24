package postgres

import (
	"context"
	"fmt"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

// Include previous rejections. Prefer a complete re-extraction over the old
// publication, even when removing comments made the article shorter.
func (s *PostStore) NextReview(ctx context.Context, version int, before string) (domain.RawPost, error) {
	var p domain.RawPost
	err := s.db.QueryRow(ctx, `
 SELECT r.id, CASE WHEN fresh THEN r.revision ELSE p.raw_revision END,p.url,
 CASE WHEN fresh THEN coalesce(nullif(r.content->>'title',''),p.title) ELSE p.title END,
 CASE WHEN fresh THEN r.content->>'content' ELSE p.content END,
 coalesce(p.source_id::text,''),coalesce(r.discovery_post_id::text,''),r.status,r.claim_id
 FROM posts p JOIN raw_posts r USING(url)
 CROSS JOIN LATERAL (SELECT r.status='extracted' AND r.revision>p.raw_revision
    AND coalesce(trim(r.content->>'content'),'')<>'' AS fresh) choice
 WHERE p.created_at <= $1::text::timestamptz AND coalesce((p.editorial_review->>'version')::int,0)<$2
 ORDER BY p.created_at,p.id LIMIT 1`, before, version).Scan(&p.ID, &p.Revision, &p.URL, &p.Title, &p.Content, &p.SourceID, &p.DiscoveryPostID, &p.Status, &p.ClaimID)
	return p, err
}

func (s *PostStore) SaveReview(ctx context.Context, p domain.RawPost, version int, output map[string]any, rejected bool) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Lock in publication order. A newer claim or revision must win over
		// an assessment that was still waiting for Jev.
		var revision int64
		var status string
		if err := tx.QueryRow(ctx, `SELECT revision,status FROM raw_posts
 WHERE id=$1 AND url=$2 AND claim_id=$3 AND status=$4 FOR UPDATE`, p.ID, p.URL, p.ClaimID, p.Status).Scan(&revision, &status); err != nil {
			return fmt.Errorf("lock review: %w", err)
		}
		current := revision == p.Revision
		if current && (status == domain.StatusExtracted || status == domain.StatusPublished || status == domain.StatusRejected) {
			next := domain.StatusPublished
			if rejected {
				next = domain.StatusRejected
			}
			if _, err := tx.Exec(ctx, `UPDATE raw_posts SET status=$2, urgency=$3, last_error=NULL,retry_count=0,claim_id=claim_id+1 WHERE id=$1`, p.ID, next, p.Urgency); err != nil {
				return err
			}
		}
		var id string
		if err := tx.QueryRow(ctx, `UPDATE posts p SET editorial_review=$1,
 content=$5,title=$6,raw_revision=$3,updated_at=now(),
 lang=CASE WHEN p.raw_revision<$3 THEN r.lang ELSE p.lang END,
 simhash=CASE WHEN p.raw_revision<$3 THEN r.simhash ELSE p.simhash END
 FROM raw_posts r WHERE p.url=$2 AND r.id=$7
 AND (p.raw_revision=$3 OR (p.raw_revision<$3 AND r.revision=$3 AND r.content->>'content'=$5))
 AND coalesce((p.editorial_review->>'version')::int,0)<$4 RETURNING p.id`, output, p.URL, p.Revision, version, p.Content, p.Title, p.ID).Scan(&id); err != nil {
			return fmt.Errorf("save review: %w", err)
		}
		if err := record(ctx, tx, domain.ChangePost, domain.OpUpdated, id); err != nil {
			return err
		}
		keys, err := previousKeys(ctx, tx, id)
		if err != nil || len(keys) == 0 {
			return err
		}
		for _, k := range keys {
			if err := lockEntity(ctx, tx, k); err != nil {
				return err
			}
		}
		var hidden bool
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM public_posts WHERE id=$1)`, id).Scan(&hidden); err != nil {
			return err
		}
		return reconcilePost(ctx, tx, domain.Post{ID: id, Content: p.Content}, p.Revision, false, nil, hidden)
	})
}

// ReviewScores returns nil for a new revision or a different question set.
func (s *PostStore) ReviewScores(ctx context.Context, p domain.RawPost, version int) (map[string]float64, error) {
	var scores map[string]float64
	err := s.db.QueryRow(ctx, `SELECT CASE WHEN raw_revision=$2 AND title=$3 AND content=$4
 AND (editorial_review->>'version')::int=$5 THEN editorial_review->'scores' END
 FROM posts WHERE url=$1`, p.URL, p.Revision, p.Title, p.Content, version).Scan(&scores)
	return scores, err
}
