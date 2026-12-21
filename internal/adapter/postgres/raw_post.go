package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	duplicateWindowDays  = 7
	maxDuplicateDistance = 3
)

const rawPostColumns = `
	id,
	source_id,
	url,
	lang,
	domain_id,
	raw_content,
	content,
	simhash,
	status,
	retry_count,
	created_at,
	discovery_post_id,
	fetched_at,
	revision,
	claim_id, manual_override`

// The content column, which carries what the fetch and extraction found until the post is created.
type rawContent struct {
	Content  string     `json:"content"`
	Title    string     `json:"title"`
	Authors  []string   `json:"authors"`
	PostedAt *time.Time `json:"posted_at,omitempty"`
}

type RawPostStore struct {
	db *database.Database
}

func NewRawPostStore(db *database.Database) RawPostStore {
	return RawPostStore{
		db: db,
	}
}

// Enqueue once. Only workers recover abandoned pending rows.
func (s *RawPostStore) EnqueueRawPost(ctx context.Context, c domain.RawPost) (domain.RawPost, bool, error) {
	return enqueue(ctx, s.db, c)
}

func enqueue(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, c domain.RawPost) (p domain.RawPost, claimed bool, err error) {
	var feed *rawContent
	if c.Title != "" || c.Content != "" || len(c.Authors) > 0 || c.PostedAt != nil {
		feed = &rawContent{Title: c.Title, Content: c.Content, Authors: c.Authors, PostedAt: c.PostedAt}
	}
	baseURL, err := domain.BaseURL(c.URL)
	if err != nil {
		return p, false, fmt.Errorf("err claim raw post %s: %w", c.URL, err)
	}

	p, err = scanRawPost(q.QueryRow(ctx, `
		WITH d AS (
			INSERT INTO domains (base_url) VALUES ($1)
			ON CONFLICT (base_url) DO UPDATE SET base_url = EXCLUDED.base_url
			RETURNING id
		)
		INSERT INTO raw_posts (source_id, discovery_post_id, url, lang, domain_id, content)
		SELECT NULLIF($2, '')::uuid, NULLIF($3, '')::uuid, $4, $5, d.id, $6 FROM d
		ON CONFLICT (url) DO UPDATE
		SET status = 'pending', revision_at = now(), revision = raw_posts.revision + 1,
			retry_count = 0, last_error = NULL, next_attempt_at = now(), duplicate_of = NULL,
			content = EXCLUDED.content, manual_override = false, source_id = EXCLUDED.source_id,
			discovery_post_id = EXCLUDED.discovery_post_id, lang = EXCLUDED.lang, domain_id = EXCLUDED.domain_id
		WHERE raw_posts.content IS NULL AND raw_posts.status IN ('failed', 'missing')
		RETURNING `+rawPostColumns,
		baseURL, c.SourceID, c.DiscoveryPostID, c.URL, c.Lang, feed,
	), domain.RawPost{})
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false, nil
	}

	if err != nil {
		return p, false, fmt.Errorf("err claim raw post %s: %w", c.URL, err)
	}

	return p, true, nil
}

// SaveContent makes the extracted article immediately eligible for evaluation.
func (s *RawPostStore) SaveContent(ctx context.Context, p domain.RawPost) (domain.RawPost, error) {
	content, err := json.Marshal(rawContent{Content: p.Content, Title: p.Title, Authors: p.Authors, PostedAt: p.PostedAt})
	if err != nil {
		return p, fmt.Errorf("err marshal raw post content %s: %w", p.URL, err)
	}

	if err := s.db.QueryRow(ctx, `
		UPDATE raw_posts
		SET source_id = coalesce(NULLIF($2, '')::uuid, source_id), domain_id = $3, lang = $4, raw_content = $5, content = $6, simhash = $7,
			status = 'extracted', revision_at = now(), next_attempt_at = now(), retry_count = 0, last_error = NULL, fetched_at = COALESCE(fetched_at, now())
		WHERE id = $1 AND revision = $8 AND claim_id = $9 AND status = 'pending'
		RETURNING status, fetched_at
		`, p.ID, p.SourceID, p.DomainID, p.Lang, p.RawContent, content, p.Simhash, p.Revision, p.ClaimID).Scan(&p.Status, &p.FetchedAt); err != nil {
		return p, fmt.Errorf("err save raw post content %s: %w", p.URL, err)
	}

	return p, nil
}

// MoveURL gives a raw post the url it redirected to. moved is false when another raw post has it.
func (s *RawPostStore) MoveURL(ctx context.Context, p domain.RawPost, url string) (moved bool, err error) {
	tag, err := s.db.Exec(ctx, `UPDATE raw_posts SET url = $2 WHERE id = $1 AND revision = $3 AND claim_id = $4 AND status = 'pending'`, p.ID, url, p.Revision, p.ClaimID)

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("err move raw post %s: %w", p.ID, err)
	}

	return tag.RowsAffected() == 1, nil
}

// Reclaim retains feed metadata for the next fetch, never the old article body.
func (s *RawPostStore) Reclaim(ctx context.Context, id string, override bool) (p domain.RawPost, claimed bool, err error) {
	p, err = scanRawPost(s.db.QueryRow(ctx, `
		UPDATE raw_posts SET status = 'pending', raw_content = NULL, content = content - 'content', simhash = NULL,
			retry_count = 0, revision_at = now(), revision = revision + 1, last_error = NULL, duplicate_of = NULL,
			next_attempt_at = now(), manual_override = $2
		WHERE id = $1 AND status <> 'pending' AND (NOT $2 OR status = 'rejected')
		RETURNING `+rawPostColumns, id, override), domain.RawPost{})
	if errors.Is(err, pgx.ErrNoRows) || isInvalidText(err) {
		return p, false, nil
	}

	if err != nil {
		return p, false, fmt.Errorf("err reclaim raw post %s: %w", id, err)
	}

	return p, true, nil
}

func scanRawPost(row pgx.Row, p domain.RawPost) (domain.RawPost, error) {
	var sourceID, rawContentText, discoveryPostID sql.NullString
	var content *rawContent

	if err := row.Scan(
		&p.ID,
		&sourceID,
		&p.URL,
		&p.Lang,
		&p.DomainID,
		&rawContentText,
		&content,
		&p.Simhash,
		&p.Status,
		&p.RetryCount,
		&p.CreatedAt,
		&discoveryPostID,
		&p.FetchedAt, &p.Revision, &p.ClaimID, &p.Override,
	); err != nil {
		return p, err
	}

	p.SourceID = sourceID.String
	p.DiscoveryPostID = discoveryPostID.String
	p.RawContent = rawContentText.String

	if content == nil {
		return p, nil
	}

	p.Content, p.Title, p.Authors, p.PostedAt = content.Content, content.Title, content.Authors, content.PostedAt

	return p, nil
}

func (s *RawPostStore) GetRawPost(ctx context.Context, id string) (domain.RawPost, error) {
	p, err := scanRawPost(s.db.QueryRow(ctx, `SELECT `+rawPostColumns+` FROM raw_posts WHERE id = $1`, id), domain.RawPost{})
	if err != nil {
		return p, fmt.Errorf("err get raw post %s: %w", id, err)
	}

	return p, nil
}
