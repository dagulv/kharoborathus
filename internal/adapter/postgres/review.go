package postgres

import (
	"context"
	"fmt"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

// Read published Markdown even if a later extraction is already queued.
func (s *PostStore) NextReview(ctx context.Context, version int, before string) (domain.RawPost, error) {
	var p domain.RawPost
	err := s.db.QueryRow(ctx, `
 SELECT r.id,p.raw_revision,p.url,p.title,p.content,coalesce(p.source_id::text,''),coalesce(r.discovery_post_id::text,'')
 FROM public_posts p JOIN raw_posts r USING(url)
 WHERE p.created_at <= $1::text::timestamptz AND coalesce((p.editorial_review->>'version')::int,0)<$2
 ORDER BY p.created_at,p.id LIMIT 1`, before, version).Scan(&p.ID, &p.Revision, &p.URL, &p.Title, &p.Content, &p.SourceID, &p.DiscoveryPostID)
	return p, err
}

func (s *PostStore) SaveReview(ctx context.Context, p domain.RawPost, version int, output map[string]any, rejected bool) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `UPDATE posts SET editorial_review=$1 WHERE url=$2 AND raw_revision=$3
 AND coalesce((editorial_review->>'version')::int,0)<$4 RETURNING id`, output, p.URL, p.Revision, version).Scan(&id); err != nil {
			return fmt.Errorf("save review: %w", err)
		}
		if !rejected {
			return nil
		}
		// Do not change the status of an in-progress replacement.
		if _, err := tx.Exec(ctx, `UPDATE raw_posts SET status='rejected' WHERE id=$1 AND revision=$2 AND status='published'`, p.ID, p.Revision); err != nil {
			return err
		}
		return record(ctx, tx, domain.ChangePost, domain.OpUpdated, id)
	})
}
