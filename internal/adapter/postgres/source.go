package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"iter"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
)

const sourceColumns = `
	id,
	domain_id,
	adapter,
	url,
	enabled,
	status,
	rate,
	lang,
	metadata,
	created_at`

type SourceStore struct {
	db *database.Database
}

func NewSourceStore(db *database.Database) SourceStore {
	return SourceStore{
		db: db,
	}
}

func (s *SourceStore) ListSources(ctx context.Context, filter domain.SourceFilter) iter.Seq2[domain.Source, error] {
	return func(yield func(domain.Source, error) bool) {
		args := []any{filter.GetLimit(), filter.GetOffset()}
		where := `WHERE deleted_at IS NULL`

		if filter.Enabled.Valid {
			args = append(args, filter.Enabled.V)
			where += fmt.Sprintf(` AND enabled = $%d`, len(args))
		}

		if filter.Status.Valid {
			args = append(args, filter.Status.V)
			where += fmt.Sprintf(` AND status = $%d`, len(args))
		}

		if filter.DomainID.Valid {
			args = append(args, filter.DomainID.V)
			where += fmt.Sprintf(` AND domain_id = $%d`, len(args))
		}

		if filter.Adapter.Valid {
			args = append(args, filter.Adapter.V)
			where += fmt.Sprintf(` AND adapter = $%d`, len(args))
		}

		col, dir := filter.GetSort()

		query := fmt.Sprintf(
			`SELECT %s FROM sources %s ORDER BY %s %s LIMIT $1 OFFSET $2`,
			sourceColumns, where, col, dir,
		)

		rows, err := s.db.Query(ctx, query, args...)
		if err != nil {
			yield(domain.Source{}, err)
			return
		}
		defer rows.Close()

		for rows.Next() {
			source, err := scanSource(rows)
			if err != nil {
				yield(domain.Source{}, err)
				return
			}

			if !yield(source, nil) {
				return
			}
		}

		if err := rows.Err(); err != nil {
			yield(domain.Source{}, err)
		}
	}
}

// An id that is not a uuid is reported as not found.
func (s *SourceStore) GetSource(ctx context.Context, id string) (domain.Source, error) {
	source, err := scanSource(s.db.QueryRow(ctx, `SELECT `+sourceColumns+` FROM sources WHERE id = $1 AND deleted_at IS NULL`, id))
	if isInvalidText(err) {
		err = pgx.ErrNoRows
	}

	if err != nil {
		return source, fmt.Errorf("err get source %s: %w", id, err)
	}

	return source, nil
}

func scanSource(row pgx.Row) (source domain.Source, err error) {
	var lang sql.NullString

	err = row.Scan(
		&source.ID,
		&source.DomainID,
		&source.Adapter,
		&source.URL,
		&source.Enabled,
		&source.Status,
		&source.Rate,
		&lang,
		&source.Metadata,
		&source.CreatedAt,
	)

	source.Lang = lang.String

	return
}

// The domain's oldest usable source. Deleted sources count, so a domain whose sources are all disabled or deleted is blocked.
func (s *SourceStore) DomainSource(ctx context.Context, domainID string) (source domain.Source, blocked bool, err error) {
	var usable bool
	var lang sql.NullString

	row := s.db.QueryRow(ctx, `
		SELECT `+sourceColumns+`, enabled AND deleted_at IS NULL AS usable
		FROM sources
		WHERE domain_id = $1
		ORDER BY usable DESC, created_at
		LIMIT 1
		`, domainID)

	err = row.Scan(
		&source.ID,
		&source.DomainID,
		&source.Adapter,
		&source.URL,
		&source.Enabled,
		&source.Status,
		&source.Rate,
		&lang,
		&source.Metadata,
		&source.CreatedAt,
		&usable,
	)

	source.Lang = lang.String
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Source{}, false, nil
	}

	if err != nil {
		return domain.Source{}, false, fmt.Errorf("err get domain source %s: %w", domainID, err)
	}

	if !usable {
		return domain.Source{}, true, nil
	}

	return source, false, nil
}

// Enabled only so it is not blocked. A proposed source is neither scraped nor trusted.
func (s *SourceStore) CreateProposed(ctx context.Context, domainID, url, fromPostID string) (id string, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO sources (domain_id, adapter, url, enabled, status) VALUES ($1, 'page', $2, true, 'proposed')
			RETURNING id
			`, domainID, url).Scan(&id); err != nil {
			return fmt.Errorf("err insert proposed source: %w", err)
		}

		if err := record(ctx, tx, domain.ChangeSource, domain.OpCreated, id); err != nil {
			return err
		}

		if fromPostID == "" {
			return nil
		} // Query provenance stays on discovery_posts.

		if _, err := tx.Exec(ctx, `INSERT INTO source_discovered_by_post (source_id, post_id) VALUES ($1, $2)`, id, fromPostID); err != nil {
			return fmt.Errorf("err insert source discovered by post: %w", err)
		}

		return nil
	})

	return id, err
}

func (s *SourceStore) ListAdminSources(ctx context.Context, includeDeleted bool) ([]domain.AdminSource, error) {
	rows, err := s.db.Query(ctx, `
		SELECT
			s.id, s.domain_id, s.adapter, s.url, s.enabled, s.status, s.rate, s.lang, s.metadata, s.created_at, s.deleted_at,
			d.base_url,
			coalesce(p.post_count, 0),
			p.last_posted_at
		FROM sources s
		JOIN domains d ON d.id = s.domain_id
		LEFT JOIN (
			SELECT source_id, count(*) AS post_count, max(posted_at) AS last_posted_at
			FROM posts
			GROUP BY source_id
		) p ON p.source_id = s.id
		WHERE $1 OR s.deleted_at IS NULL
		ORDER BY s.created_at DESC, s.id
		`, includeDeleted)
	if err != nil {
		return nil, fmt.Errorf("err list admin sources: %w", err)
	}
	defer rows.Close()

	out := []domain.AdminSource{}

	for rows.Next() {
		var a domain.AdminSource
		var lang sql.NullString
		if err := rows.Scan(
			&a.ID, &a.DomainID, &a.Adapter, &a.URL, &a.Enabled, &a.Status, &a.Rate, &lang, &a.Metadata, &a.CreatedAt, &a.DeletedAt,
			&a.DomainURL, &a.PostCount, &a.LastPostedAt,
		); err != nil {
			return nil, fmt.Errorf("err scan admin source: %w", err)
		}

		a.Lang = lang.String

		out = append(out, a)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("err read admin sources: %w", err)
	}

	return out, nil
}

// Only a live source blocks the same listing, so a deleted one can be added again.
func (s *SourceStore) CreateSource(ctx context.Context, in domain.NewSource) (id string, err error) {
	baseURL, err := domain.BaseURL(in.URL)
	if err != nil {
		return "", fmt.Errorf("err base url: %w", err)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("err begin: %w", err)
	}
	defer tx.Rollback(ctx)

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sources WHERE url = $1 AND deleted_at IS NULL)`, in.ListingURL).Scan(&exists); err != nil {
		return "", fmt.Errorf("err check source: %w", err)
	}

	if exists {
		return "", domain.ErrSourceExists
	}

	var domainID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO domains (base_url)
		VALUES ($1)
		ON CONFLICT (base_url) DO UPDATE SET base_url = EXCLUDED.base_url
		RETURNING id
		`, baseURL).Scan(&domainID); err != nil {
		return "", fmt.Errorf("err upsert domain: %w", err)
	}

	if err := tx.QueryRow(ctx, `
		INSERT INTO sources (domain_id, adapter, url, enabled, rate, lang)
		VALUES ($1, $2, $3, true, $4, $5)
		RETURNING id
		`, domainID, in.Adapter, in.ListingURL, in.Rate, in.Lang).Scan(&id); err != nil {
		return "", fmt.Errorf("err insert source: %w", err)
	}

	if err := record(ctx, tx, domain.ChangeSource, domain.OpCreated, id); err != nil {
		return "", err
	}

	if _, err := tx.Exec(ctx, `INSERT INTO backfill_jobs(source_id) VALUES ($1) ON CONFLICT DO NOTHING`, id); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("err commit source: %w", err)
	}

	return id, nil
}

// Keeping a flagged source makes it active again. Disabling it keeps the flag, so it gets reviewed before it runs again.
// Returns the status the source had, since approving a proposed source is its first scrape.
func (s *SourceStore) ReviewSource(ctx context.Context, id string, enabled bool) (was string, err error) {
	err = s.db.QueryRow(ctx, `
		WITH updated AS (
			UPDATE sources s
			SET enabled = $2, status = CASE WHEN $2 THEN 'active' ELSE s.status END
			FROM (SELECT id, status FROM sources WHERE id = $1) old
			WHERE s.id = old.id AND s.deleted_at IS NULL
			RETURNING s.id, old.status AS was
		), queued AS (
			INSERT INTO backfill_jobs(source_id) SELECT id FROM updated WHERE was='proposed' AND $2 ON CONFLICT DO NOTHING
		), recorded AS (
			INSERT INTO changes (kind, op, ref) SELECT 'source', 'updated', id::text FROM updated
		)
		SELECT was FROM updated
		`, id, enabled).Scan(&was)
	if isInvalidText(err) {
		err = pgx.ErrNoRows
	}

	if err != nil {
		return "", fmt.Errorf("err review source %s: %w", id, err)
	}

	return was, nil
}

// Scheduling must see the whole active set, independent of API page limits.
func (s *SourceStore) ActiveSources(ctx context.Context) ([]domain.Source, error) {
	rows, err := s.db.Query(ctx, `SELECT `+sourceColumns+` FROM sources WHERE deleted_at IS NULL AND enabled AND status='active' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Source, error) { return scanSource(row) })
}

// ActiveFeed checks the configured feed identity without granting authority to every active source.
func (s *SourceStore) ActiveFeed(ctx context.Context, id, feed string) (bool, error) {
	var active bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sources WHERE id=$1 AND url=$2 AND adapter='rss' AND enabled AND status='active' AND deleted_at IS NULL)`, id, feed).Scan(&active)
	return active, err
}
