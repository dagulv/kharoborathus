package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	duplicateWindowDays  = 7
	maxDuplicateDistance = 3
)

const listLinks = discovery.ListLinks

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
	claim_id, manual_override, urgency, rushed_at, duplicate_of`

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
		-- A redirect moved the list's row away, so this address would get a public one.
		WHERE NOT EXISTS (
			SELECT FROM `+listLinks+` AND p.url = $4
				AND EXISTS (SELECT FROM raw_posts r WHERE r.discovery_post_id = p.id AND r.url <> $4)
		)
		ON CONFLICT (url) DO UPDATE
		SET status = 'pending', revision_at = now(), revision = raw_posts.revision + 1,
			retry_count = 0, last_error = NULL, next_attempt_at = now(), duplicate_of = NULL, urgency = NULL,
			content = EXCLUDED.content, manual_override = false, lang = EXCLUDED.lang, domain_id = EXCLUDED.domain_id,
			-- A release list's link keeps the row private, whoever finds the address again.
			(source_id, discovery_post_id) = (
				SELECT CASE WHEN listed THEN raw_posts.source_id ELSE EXCLUDED.source_id END,
					CASE WHEN listed THEN raw_posts.discovery_post_id ELSE EXCLUDED.discovery_post_id END
				FROM (SELECT EXISTS (SELECT FROM `+listLinks+` AND p.id = raw_posts.discovery_post_id) AS listed) l
			)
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
			retry_count = 0, revision_at = now(), revision = revision + 1, last_error = NULL, duplicate_of = NULL, urgency = NULL,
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
		&p.FetchedAt, &p.Revision, &p.ClaimID, &p.Override, &p.Urgency, &p.RushedAt, &p.DuplicateOf,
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

func (s *RawPostStore) BackfillDuplicates(ctx context.Context) (int, error) {
	conn, err := lockedConn(ctx, s.db, "raw_posts/backfill_duplicates")
	if err != nil {
		return 0, err
	}
	defer conn.Close(ctx)

	rows, err := conn.Query(ctx, `
		SELECT id, url, created_at, simhash FROM raw_posts
		WHERE status = 'duplicate' AND duplicate_of IS NULL
		ORDER BY created_at, id
		`)
	if err != nil {
		return 0, fmt.Errorf("err query legacy duplicates: %w", err)
	}

	legacy, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p domain.RawPost, err error) {
		err = row.Scan(&p.ID, &p.URL, &p.CreatedAt, &p.Simhash)
		return
	})
	if err != nil {
		return 0, fmt.Errorf("err scan legacy duplicates: %w", err)
	}

	n := 0

	for _, p := range legacy {
		set := false
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			var originalID string
			err := tx.QueryRow(ctx, `
 SELECT id FROM raw_posts WHERE status IN ('accepted','published')
 AND revision_at BETWEEN $1::timestamptz - make_interval(days => $2) AND $1
 AND bit_count((simhash # $3::bigint)::bit(64)) <= $4
 ORDER BY revision_at,id LIMIT 1 FOR SHARE
 `, p.CreatedAt, duplicateWindowDays, p.Simhash, maxDuplicateDistance).Scan(&originalID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE raw_posts SET duplicate_of = $2 WHERE id = $1 AND status = 'duplicate' AND duplicate_of IS NULL`, p.ID, originalID)
			if err != nil {
				return fmt.Errorf("err set original: %w", err)
			}

			if set = tag.RowsAffected() == 1; !set {
				return nil
			}

			return recordDuplicate(ctx, tx, p.ID)
		})
		if err != nil {
			return n, fmt.Errorf("err backfill duplicate %s: %w", p.ID, err)
		}

		if set {
			n++
		}
	}

	return n, nil
}

// ClaimPeakSlot gives the post a slot of the current UTC day while fewer than limit are taken.
// A post that already holds today's slot gets true without being counted again.
// The advisory lock serializes claims, since under READ COMMITTED concurrent counts would both see room.
func (s *RawPostStore) ClaimPeakSlot(ctx context.Context, p domain.RawPost, limit int) (claimed bool, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('raw_posts/peak_slot'))`); err != nil {
			return fmt.Errorf("err lock peak slots: %w", err)
		}

		if err := tx.QueryRow(ctx, `
			WITH day AS (
				SELECT date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS start
			), held AS (
				SELECT 1 FROM raw_posts, day WHERE id = $1 AND revision=$3 AND claim_id=$4 AND status='accepted' AND rushed_at >= day.start
			), taken AS (
				UPDATE raw_posts SET rushed_at = now() FROM day
				WHERE id = $1 AND revision=$3 AND claim_id=$4 AND status='accepted' AND (rushed_at IS NULL OR rushed_at < day.start)
					AND (SELECT count(*) FROM raw_posts WHERE rushed_at >= day.start) < $2
				RETURNING 1
			)
			SELECT EXISTS (SELECT 1 FROM held) OR EXISTS (SELECT 1 FROM taken)
			`, p.ID, limit, p.Revision, p.ClaimID).Scan(&claimed); err != nil {
			return fmt.Errorf("err claim slot: %w", err)
		}

		return nil
	})
	if err != nil {
		return false, fmt.Errorf("err claim peak slot %s: %w", p.ID, err)
	}

	return claimed, nil
}
