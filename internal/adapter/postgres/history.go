package postgres

import (
	"context"
	"errors"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

// Only parentless, operator-approved company searches may supply private history.
func (s *RawPostStore) ResearchCompany(ctx context.Context, discoveryID string) (string, error) {
	var company string
	err := s.db.QueryRow(ctx, `SELECT q.normalized_entity FROM discovery_posts d
 JOIN discovery_search_queries q ON q.id=d.discovery_search_query_id
 LEFT JOIN entities e ON e.key=coalesce((SELECT key FROM entity_aliases WHERE alias=q.normalized_entity),q.normalized_entity)
 WHERE d.id=$1 AND d.from_post_id IS NULL AND q.research_key IS NOT NULL
 AND q.instrument_id>0 AND coalesce(e.enabled AND e.kind='company',true)`, discoveryID).Scan(&company)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return company, err
}

// Finish the news rejection and preserve the private document in one statement.
// A reclaimed lease must not leave evidence for the wrong revision.
func (s *RawPostStore) ArchiveResearch(ctx context.Context, p domain.RawPost, body, digest string, evidence any) (bool, error) {
	tag, err := s.db.Exec(ctx, `WITH stopped AS (
 UPDATE raw_posts SET status='rejected',last_error='outside news window; archived for research',content=NULL
 WHERE id=$1 AND revision=$2 AND claim_id=$3 AND status='pending'
 RETURNING id,revision,discovery_post_id)
 INSERT INTO research_documents(raw_id,revision,query_id,domain_id,url,title,published_at,body,digest,evidence)
 SELECT r.id,r.revision,d.discovery_search_query_id,$4,$5,$6,$7,$8,$9,$10
 FROM stopped r JOIN discovery_posts d ON d.id=r.discovery_post_id
 JOIN discovery_search_queries q ON q.id=d.discovery_search_query_id
 WHERE q.research_key IS NOT NULL AND d.from_post_id IS NULL`,
		p.ID, p.Revision, p.ClaimID, p.DomainID, p.URL, p.Title, p.PostedAt, body, digest, evidence)
	return tag.RowsAffected() == 1, err
}
