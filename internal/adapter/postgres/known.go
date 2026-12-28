package postgres

import (
	"context"
	"errors"
	"fmt"

	discovery "github.com/dagulv/kharoborathus/internal/adapter/search"
	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

// Known is a stored post that a release list also gave.
type Known struct {
	QueryID string
	Post    domain.RawPost
	Target  domain.ResearchTarget
}

// knownRow scans the columns that follow rawPostColumns.
type knownRow struct {
	pgx.Row
	extra []any
}

func (r knownRow) Scan(dest ...any) error {
	return r.Row.Scan(append(dest, r.extra...)...)
}

// ClaimKnown counts an attempt to read a stored post for a release list.
// The advisory lock keeps two workers from choosing the same post.
func (s *RawPostStore) ClaimKnown(ctx context.Context) (k Known, found bool, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('known_releases/claim'))`); err != nil {
			return fmt.Errorf("err lock known releases: %w", err)
		}

		if _, err := tx.Exec(ctx, `UPDATE known_releases k SET failed='three attempts without a document'
 WHERE attempts>=3 AND failed IS NULL AND next_attempt_at<=now()
 AND NOT EXISTS (SELECT FROM research_documents h JOIN discovery_search_queries q ON q.id=h.query_id
  WHERE h.raw_id=k.raw_id AND h.revision=k.revision AND q.instrument_id=k.instrument_id)`); err != nil {
			return fmt.Errorf("err fail known releases: %w", err)
		}

		var instrument int64
		// The lateral lookups keep the planner on the address indexes.
		p, err := scanRawPost(knownRow{tx.QueryRow(ctx, `WITH pick AS (
 SELECT r.id AS raw_id,q.id AS query_id,q.instrument_id,q.normalized_entity,`+issuerOrigins+` AS origins
 FROM discovery_search_queries q `+companyAllowed+`
 CROSS JOIN LATERAL jsonb_array_elements_text(CASE WHEN jsonb_typeof(q.result->'urls')='array' THEN q.result->'urls' ELSE '[]' END) link(url)
 CROSS JOIN LATERAL `+discovery.KnownPosts+` r
 WHERE a.allowed AND `+discovery.KnownReadable+`
 AND NOT EXISTS (SELECT FROM research_documents h WHERE h.raw_id=r.id AND h.revision=r.revision)
 AND NOT EXISTS (SELECT FROM known_releases k WHERE k.instrument_id=q.instrument_id AND k.raw_id=r.id AND k.revision=r.revision
  AND NOT `+discovery.KnownStartsOver+` AND (k.failed IS NOT NULL OR k.attempts>=3 OR k.next_attempt_at>now()))
 ORDER BY q.created_at DESC,r.id LIMIT 1)
 SELECT `+rawPostColumns+`,query_id,instrument_id,normalized_entity,origins
 FROM raw_posts JOIN pick ON raw_id=id`),
			[]any{&k.QueryID, &instrument, &k.Target.Company, &k.Target.Origins}}, domain.RawPost{})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("err find known release: %w", err)
		}

		if _, err := tx.Exec(ctx, `INSERT INTO known_releases AS k(instrument_id,raw_id,revision,attempts,next_attempt_at)
 VALUES($1,$2,$3,1,now()+interval '10 minutes')
 ON CONFLICT(instrument_id,raw_id,revision) DO UPDATE
 SET attempts=CASE WHEN (SELECT `+discovery.KnownStartsOver+` FROM discovery_search_queries q WHERE q.id=$4) THEN 1 ELSE k.attempts+1 END,
 failed=NULL,next_attempt_at=EXCLUDED.next_attempt_at`, instrument, p.ID, p.Revision, k.QueryID); err != nil {
			return fmt.Errorf("err count attempt for %s: %w", p.URL, err)
		}

		k.Post, k.Target.List, found = p, true, true
		return nil
	})
	if err != nil {
		return Known{}, false, fmt.Errorf("err claim known release: %w", err)
	}

	return k, found, nil
}

// ArchiveKnown is false when the post has a newer revision or already has a document.
func (s *RawPostStore) ArchiveKnown(ctx context.Context, k Known, body, digest string, evidence any) (bool, error) {
	p := k.Post
	tag, err := s.db.Exec(ctx, insertDocument+`
 FROM raw_posts r JOIN discovery_search_queries q ON q.id=$3
 WHERE r.id=$1 AND r.revision=$2
 ON CONFLICT(raw_id,revision) DO NOTHING`,
		p.ID, p.Revision, k.QueryID, p.DomainID, p.URL, p.Title, p.PostedAt, body, digest, evidence)
	if err != nil {
		return false, fmt.Errorf("err archive known release %s: %w", p.URL, err)
	}

	return tag.RowsAffected() == 1, nil
}

// DelayKnown gives the claimed attempt back, since model downtime can outlast all three.
func (s *RawPostStore) DelayKnown(ctx context.Context, k Known) error {
	if _, err := s.db.Exec(ctx, `UPDATE known_releases k SET attempts=k.attempts-1,next_attempt_at=now()+interval '1 hour'
 FROM discovery_search_queries q
 WHERE q.id=$3 AND k.instrument_id=q.instrument_id AND k.raw_id=$1 AND k.revision=$2`,
		k.Post.ID, k.Post.Revision, k.QueryID); err != nil {
		return fmt.Errorf("err delay known release %s: %w", k.Post.URL, err)
	}

	return nil
}

// FailKnown stops further attempts to read this revision for the list's issuer.
func (s *RawPostStore) FailKnown(ctx context.Context, k Known, reason string) error {
	if _, err := s.db.Exec(ctx, `UPDATE known_releases k SET failed=$4 FROM discovery_search_queries q
 WHERE q.id=$3 AND k.instrument_id=q.instrument_id AND k.raw_id=$1 AND k.revision=$2`,
		k.Post.ID, k.Post.Revision, k.QueryID, reason); err != nil {
		return fmt.Errorf("err fail known release %s: %w", k.Post.URL, err)
	}

	return nil
}
