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
	urgency,
	rushed_at,
	duplicate_of`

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

// An empty SourceID or DiscoveryPostID is stored as NULL.
type Claim struct {
	URL             string
	Lang            string
	SourceID        string
	DiscoveryPostID string
}

// ClaimRawPost stores the url as pending before it is fetched, so every step can log against its id.
// A url already stored is claimed again only when it stopped before it had content, as a link
// with no row always was, or when the same discovered link retries after an error.
// claimed is false when another sync owns the url or it is done.
func (s *RawPostStore) ClaimRawPost(ctx context.Context, c Claim) (p domain.RawPost, claimed bool, err error) {
	baseURL, err := domain.BaseURL(c.URL)
	if err != nil {
		return p, false, fmt.Errorf("err claim raw post %s: %w", c.URL, err)
	}

	p, err = scanRawPost(s.db.QueryRow(ctx, `
		WITH d AS (
			INSERT INTO domains (base_url) VALUES ($1)
			ON CONFLICT (base_url) DO UPDATE SET base_url = EXCLUDED.base_url
			RETURNING id
		)
		INSERT INTO raw_posts (source_id, discovery_post_id, url, lang, domain_id)
		SELECT NULLIF($2, '')::uuid, NULLIF($3, '')::uuid, $4, $5, d.id FROM d
		ON CONFLICT (url) DO UPDATE SET status = 'pending', created_at = now()
		WHERE raw_posts.content IS NULL AND (
			raw_posts.status IN ('failed', 'missing')
			OR (raw_posts.status = 'pending' AND raw_posts.created_at < now() - interval '5 minutes')
			OR (raw_posts.status = 'pending' AND raw_posts.discovery_post_id = EXCLUDED.discovery_post_id)
		)
		RETURNING `+rawPostColumns,
		baseURL, c.SourceID, c.DiscoveryPostID, c.URL, c.Lang,
	), domain.RawPost{})
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false, nil
	}

	if err != nil {
		return p, false, fmt.Errorf("err claim raw post %s: %w", c.URL, err)
	}

	return p, true, nil
}

// An empty SourceID keeps the stored one. created_at moves to now, since the duplicate check and
// the catch-up jobs count a post's age from when its content arrived.
func (s *RawPostStore) SaveContent(ctx context.Context, p domain.RawPost) (domain.RawPost, error) {
	content, err := json.Marshal(rawContent{Content: p.Content, Title: p.Title, Authors: p.Authors, PostedAt: p.PostedAt})
	if err != nil {
		return p, fmt.Errorf("err marshal raw post content %s: %w", p.URL, err)
	}

	if err := s.db.QueryRow(ctx, `
		UPDATE raw_posts
		SET source_id = coalesce(NULLIF($2, '')::uuid, source_id), domain_id = $3, lang = $4, raw_content = $5, content = $6, simhash = $7, created_at = now(), fetched_at = COALESCE(fetched_at, now())
		WHERE id = $1
		RETURNING created_at, fetched_at
		`, p.ID, p.SourceID, p.DomainID, p.Lang, p.RawContent, content, p.Simhash).Scan(&p.CreatedAt, &p.FetchedAt); err != nil {
		return p, fmt.Errorf("err save raw post content %s: %w", p.URL, err)
	}

	return p, nil
}

// MoveURL gives a raw post the url it redirected to. moved is false when another raw post has it.
func (s *RawPostStore) MoveURL(ctx context.Context, id, url string) (moved bool, err error) {
	_, err = s.db.Exec(ctx, `UPDATE raw_posts SET url = $2 WHERE id = $1`, id, url)

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("err move raw post %s: %w", id, err)
	}

	return true, nil
}

// Reclaim puts a raw post back to pending for a resync, as a fresh claim with no content. The
// returned post keeps its old content, which the resync falls back to when the page fails to fetch.
// claimed is false when the post is unknown or still in the pipeline.
func (s *RawPostStore) Reclaim(ctx context.Context, id string) (p domain.RawPost, claimed bool, err error) {
	p, err = scanRawPost(s.db.QueryRow(ctx, `
		WITH old AS (
			SELECT `+rawPostColumns+` FROM raw_posts
			WHERE id = $1 AND (status <> 'pending' OR created_at < now() - interval '5 minutes')
			FOR UPDATE
		), reset AS (
			UPDATE raw_posts r
			SET status = 'pending', raw_content = NULL, content = NULL, simhash = NULL, retry_count = 0, created_at = now(), urgency = NULL, rushed_at = NULL, duplicate_of = NULL
			FROM old WHERE r.id = old.id
		)
		SELECT `+rawPostColumns+` FROM old
		`, id), domain.RawPost{})
	if errors.Is(err, pgx.ErrNoRows) || isInvalidText(err) {
		return p, false, nil
	}

	if err != nil {
		return p, false, fmt.Errorf("err reclaim raw post %s: %w", id, err)
	}

	p.Status = domain.StatusPending
	p.Urgency, p.RushedAt, p.DuplicateOf = nil, nil, nil

	return p, true, nil
}

// Only earlier rows count, so of two near-identical posts exactly one is the duplicate. A match
// that is a duplicate gives its original, and one with no original is skipped. p's own duplicates
// are skipped, since a resync moves p's created_at past theirs.
func (s *RawPostStore) FindDuplicate(ctx context.Context, p domain.RawPost) (originalID string, found bool, err error) {
	if p.Simhash == nil {
		return "", false, nil
	}

	err = s.db.QueryRow(ctx, `
		SELECT COALESCE(duplicate_of, id) FROM raw_posts
		WHERE (created_at, id) < ($1, $2)
			AND created_at > $1 - make_interval(days => $4)
			AND bit_count((simhash # $3::bigint)::bit(64)) <= $5
			AND duplicate_of IS DISTINCT FROM $2
			AND (status <> 'duplicate' OR duplicate_of IS NOT NULL)
		ORDER BY created_at, id
		LIMIT 1
		`, p.CreatedAt, p.ID, *p.Simhash, duplicateWindowDays, maxDuplicateDistance).Scan(&originalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("err find duplicate %s: %w", p.URL, err)
	}

	return originalID, true, nil
}

// BackfillDuplicates gives each legacy duplicate the original FindDuplicate finds. Each is committed
// on its own, so a later duplicate can reach the original through an earlier one's new pointer.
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
		originalID, found, err := s.FindDuplicate(ctx, p)
		if err != nil {
			return n, err
		}

		if !found {
			continue
		}

		set := false

		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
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

func (s *RawPostStore) SetStatus(ctx context.Context, id, status string) error {
	if _, err := s.db.Exec(ctx, `UPDATE raw_posts SET status = $2 WHERE id = $1`, id, status); err != nil {
		return fmt.Errorf("err set raw post status: %w", err)
	}

	return nil
}

// SaveStatus writes the status, the urgency score and the duplicate's original together. A nil
// urgency or duplicateOf stores NULL. A new original takes over the duplicates of id.
func (s *RawPostStore) SaveStatus(ctx context.Context, id, status string, urgency *float64, duplicateOf *string) error {
	if duplicateOf == nil {
		if _, err := s.db.Exec(ctx, `UPDATE raw_posts SET status = $2, urgency = $3, duplicate_of = NULL WHERE id = $1`, id, status, urgency); err != nil {
			return fmt.Errorf("err save raw post status: %w", err)
		}

		return nil
	}

	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Waits for SavePost of the original to commit, so either this or that records the duplicate.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM raw_posts WHERE id = $1 FOR SHARE`, *duplicateOf); err != nil {
			return fmt.Errorf("err lock original: %w", err)
		}

		if _, err := tx.Exec(ctx, `UPDATE raw_posts SET status = $2, urgency = $3, duplicate_of = $4 WHERE id = $1`, id, status, urgency, *duplicateOf); err != nil {
			return fmt.Errorf("err update status: %w", err)
		}

		rows, err := tx.Query(ctx, `UPDATE raw_posts SET duplicate_of = $2 WHERE duplicate_of = $1 RETURNING id`, id, *duplicateOf)
		if err != nil {
			return fmt.Errorf("err repoint duplicates: %w", err)
		}

		moved, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("err scan repointed duplicates: %w", err)
		}

		for _, m := range moved {
			if err := recordDuplicate(ctx, tx, m); err != nil {
				return err
			}
		}

		return recordDuplicate(ctx, tx, id)
	})
	if err != nil {
		return fmt.Errorf("err save raw post status %s: %w", id, err)
	}

	return nil
}

// ClaimPeakSlot gives the post a slot of the current UTC day while fewer than limit are taken.
// A post that already holds today's slot gets true without being counted again.
// The advisory lock serializes claims, since under READ COMMITTED concurrent counts would both see room.
func (s *RawPostStore) ClaimPeakSlot(ctx context.Context, id string, limit int) (claimed bool, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('raw_posts/peak_slot'))`); err != nil {
			return fmt.Errorf("err lock peak slots: %w", err)
		}

		if err := tx.QueryRow(ctx, `
			WITH day AS (
				SELECT date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS start
			), held AS (
				SELECT 1 FROM raw_posts, day WHERE id = $1 AND rushed_at >= day.start
			), taken AS (
				UPDATE raw_posts SET rushed_at = now() FROM day
				WHERE id = $1 AND (rushed_at IS NULL OR rushed_at < day.start)
					AND (SELECT count(*) FROM raw_posts WHERE rushed_at >= day.start) < $2
				RETURNING 1
			)
			SELECT EXISTS (SELECT 1 FROM held) OR EXISTS (SELECT 1 FROM taken)
			`, id, limit).Scan(&claimed); err != nil {
			return fmt.Errorf("err claim slot: %w", err)
		}

		return nil
	})
	if err != nil {
		return false, fmt.Errorf("err claim peak slot %s: %w", id, err)
	}

	return claimed, nil
}

func (s *RawPostStore) GetRawPost(ctx context.Context, id string) (domain.RawPost, error) {
	p, err := scanRawPost(s.db.QueryRow(ctx, `SELECT `+rawPostColumns+` FROM raw_posts WHERE id = $1`, id), domain.RawPost{})
	if err != nil {
		return p, fmt.Errorf("err get raw post %s: %w", id, err)
	}

	return p, nil
}

// The age gap keeps the job off posts the live pipeline is handling.
func (s *RawPostStore) ListPending(ctx context.Context, limit int, minAge time.Duration) ([]domain.RawPost, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+rawPostColumns+` FROM raw_posts
		WHERE status = 'pending' AND content IS NOT NULL AND created_at < now() - $2::interval
		ORDER BY created_at
		LIMIT $1
		`, limit, minAge)
	if err != nil {
		return nil, fmt.Errorf("err query pending raw posts: %w", err)
	}

	posts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.RawPost, error) {
		return scanRawPost(row, domain.RawPost{})
	})
	if err != nil {
		return nil, fmt.Errorf("err scan pending raw posts: %w", err)
	}

	return posts, nil
}

// Posts that keep failing go behind the rest, and the age gap keeps the job off posts the live path is handling.
func (s *RawPostStore) ListUnenriched(ctx context.Context, limit int, minAge time.Duration, maxRetries int) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT r.id FROM raw_posts r
		WHERE (r.status = 'accepted' OR (r.status = 'failed' AND r.retry_count < $3))
			AND r.content IS NOT NULL
			AND r.created_at < now() - $2::interval
			AND NOT EXISTS (SELECT 1 FROM posts p WHERE p.url = r.url AND p.updated_at >= r.created_at)
		ORDER BY r.retry_count, r.created_at
		LIMIT $1
		`, limit, minAge, maxRetries)
	if err != nil {
		return nil, fmt.Errorf("err query unenriched raw posts: %w", err)
	}

	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("err scan unenriched raw posts: %w", err)
	}

	return ids, nil
}

// Eligible like ListUnenriched, but only recent posts scored at or above the threshold, newest first.
func (s *RawPostStore) ListUrgent(ctx context.Context, limit int, minAge, maxAge time.Duration, threshold float64, maxRetries, slots int) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		WITH day AS (
			SELECT date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS start
		)
		SELECT r.id FROM raw_posts r, day
		WHERE (r.rushed_at >= day.start OR (SELECT count(*) FROM raw_posts WHERE rushed_at >= day.start) < $6)
			AND (r.status = 'accepted' OR (r.status = 'failed' AND r.retry_count < $5))
			AND r.content IS NOT NULL
			AND r.urgency >= $4
			AND r.created_at < now() - $2::interval
			AND r.fetched_at > now() - $3::interval
			AND NOT EXISTS (SELECT 1 FROM posts p WHERE p.url = r.url AND p.updated_at >= r.created_at)
		ORDER BY r.retry_count, r.fetched_at DESC
		LIMIT $1
		`, limit, minAge, maxAge, threshold, maxRetries, slots)
	if err != nil {
		return nil, fmt.Errorf("err query urgent raw posts: %w", err)
	}

	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("err scan urgent raw posts: %w", err)
	}

	return ids, nil
}

func (s *RawPostStore) FailEnrich(ctx context.Context, id string) error {
	if _, err := s.db.Exec(ctx, `UPDATE raw_posts SET status = 'failed', retry_count = retry_count + 1 WHERE id = $1`, id); err != nil {
		return fmt.Errorf("err fail enrich: %w", err)
	}

	return nil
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
		&p.FetchedAt,
		&p.Urgency,
		&p.RushedAt,
		&p.DuplicateOf,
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
