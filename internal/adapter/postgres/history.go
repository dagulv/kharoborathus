package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

// Both read the search query as q. issuerOrigins also needs companyAllowed.
const (
	companyAllowed = `LEFT JOIN entities e ON e.key=coalesce((SELECT key FROM entity_aliases WHERE alias=q.normalized_entity),q.normalized_entity)
 CROSS JOIN LATERAL (SELECT coalesce(e.enabled AND e.kind='company',true) AS allowed) a`

	issuerOrigins = `ARRAY(SELECT o FROM research_registry g
  CROSS JOIN LATERAL jsonb_array_elements(g.snapshot->'Issuers') i
  CROSS JOIN LATERAL jsonb_array_elements_text(CASE WHEN jsonb_typeof(i->'Origins')='array' THEN i->'Origins' ELSE '[]' END) o
  WHERE a.allowed AND g.active AND g.expires_at>now()
  AND i->>'instrument'=q.instrument_id::text AND i->>'company'=q.normalized_entity)`
)

// Reads the raw post as r and the search query as q.
const insertDocument = `INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT r.id,r.revision,q.id,$4,$5,$6,$7,$8,$9,$10`

// Only parentless, operator-approved company searches may supply private history.
// A blocked company's list stays a list, so it is never published.
func (s *RawPostStore) ResearchTarget(ctx context.Context, discoveryID string) (domain.ResearchTarget, error) {
	var t domain.ResearchTarget
	err := s.db.QueryRow(ctx, `SELECT CASE WHEN a.allowed THEN q.normalized_entity ELSE '' END,
 starts_with(q.query,'https://'),
 `+issuerOrigins+`
 FROM discovery_posts d
 JOIN discovery_search_queries q ON q.id=d.discovery_search_query_id
 `+companyAllowed+`
 WHERE d.id=$1 AND d.from_post_id IS NULL AND q.research_key IS NOT NULL AND q.instrument_id>0`,
		discoveryID).Scan(&t.Company, &t.List, &t.Origins)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ResearchTarget{}, nil
	}
	if err != nil {
		return domain.ResearchTarget{}, fmt.Errorf("err get research target: %w", err)
	}
	return t, nil
}

// Finish the news rejection and preserve the private document in one statement.
// A reclaimed lease must not leave evidence for the wrong revision.
func (s *RawPostStore) ArchiveResearch(ctx context.Context, p domain.RawPost, body, digest string, evidence any) (bool, error) {
	tag, err := s.db.Exec(ctx, `WITH stopped AS (
 UPDATE raw_posts SET status='rejected',last_error='archived for research',content=NULL
 WHERE id=$1 AND revision=$2 AND claim_id=$3 AND status='pending'
 RETURNING id,revision,discovery_post_id)
 `+insertDocument+`
 FROM stopped r JOIN discovery_posts d ON d.id=r.discovery_post_id
 JOIN discovery_search_queries q ON q.id=d.discovery_search_query_id
 WHERE q.research_key IS NOT NULL AND d.from_post_id IS NULL`,
		p.ID, p.Revision, p.ClaimID, p.DomainID, p.URL, p.Title, p.PostedAt, body, digest, evidence)
	return tag.RowsAffected() == 1, err
}
