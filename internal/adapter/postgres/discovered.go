package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
)

type DiscoveredStore struct {
	db *database.Database
}

func NewDiscoveredStore(db *database.Database) DiscoveredStore {
	return DiscoveredStore{
		db: db,
	}
}

type Discovered struct {
	ID         string
	URL        string
	FromPostID string
	RawID      string
	QueryID    string // empty for a link found in a post
}

// FromPost is the post a discovered link was found in.
func (s *RawPostStore) FromPost(ctx context.Context, id string) (postID string, err error) {
	if err = s.db.QueryRow(ctx, `SELECT coalesce(from_post_id::text,'') FROM discovery_posts WHERE id = $1`, id).Scan(&postID); err != nil {
		return "", fmt.Errorf("err get discovered post %s source post: %w", id, err)
	}

	return postID, nil
}

// EnqueuePending transfers ownership to a raw row in one transaction.
// Match on the link ID because redirects can change the raw URL.
func (s *DiscoveredStore) EnqueuePending(ctx context.Context, windowDays int) (d Discovered, found bool, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT id, url, coalesce(from_post_id::text,''), COALESCE(discovery_search_query_id::text, '')
			FROM discovery_posts d
			WHERE status = 'pending' AND created_at > now() - make_interval(days => $1)
				AND NOT EXISTS (SELECT FROM raw_posts WHERE discovery_post_id = d.id)
			ORDER BY created_at DESC LIMIT 1 FOR UPDATE SKIP LOCKED
			`, windowDays).Scan(&d.ID, &d.URL, &d.FromPostID, &d.QueryID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		p, ok, err := enqueue(ctx, tx, domain.RawPost{URL: d.URL, DiscoveryPostID: d.ID})
		if err != nil {
			return err
		}
		// The row may keep an earlier link, which leaves this one with nothing to do.
		if !ok || p.DiscoveryPostID != d.ID {
			_, err = tx.Exec(ctx, `
				UPDATE discovery_posts SET status = 'duplicate', checked_at = now()
				WHERE id = $1 AND NOT EXISTS (SELECT FROM raw_posts WHERE discovery_post_id = $1)
				`, d.ID)
			return err
		}
		d.RawID = p.ID
		return nil
	})
	return
}
