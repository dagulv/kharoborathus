package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/lib/database"
	"github.com/jackc/pgx/v5"
)

type EdgeStore struct{ db *database.Database }

func NewEdgeStore(db *database.Database) EdgeStore { return EdgeStore{db: db} }

const evidenceJSON = `jsonb_build_object(
 'assertionId',a.id,'postId',a.post_id,'revision',a.post_revision,'quote',a.quote,
 'at',a.published_at,'statement',a.statement,'props',a.props,
 'validFrom',a.valid_from,'validTo',a.valid_to,'trusted',a.trusted)`

// Rank before limiting the evidence array so counts and bounds span every eligible post.
const readEdges = `
 SELECT g.id,g.type,g.valid_from::text,g.valid_to::text,g.props,g.support,g.disputed,
        g.observed_at,g.created_at,g.updated_at,
        f.id,f.key,f.name,f.kind,t.id,t.key,t.name,t.kind,
        stats.posts,stats.first_at,stats.latest_at,stats.evidence
 FROM supported_edges g
 JOIN entities f ON f.key=g.from_entity
 JOIN entities t ON t.key=g.to_entity
 CROSS JOIN LATERAL (
   SELECT count(DISTINCT coalesce(a.post_id,a.raw_id)) AS posts,min(a.published_at) AS first_at,max(a.published_at) AS latest_at,
          jsonb_agg(` + evidenceJSON + ` || CASE WHEN a.raw_id IS NULL THEN '{}'::jsonb
 ELSE jsonb_build_object('rawId',a.raw_id,'url',a.url,'reviewUrl',a.review_url) END ORDER BY a.rank) FILTER (WHERE $3 OR a.rank<=3) AS evidence
   FROM (
     SELECT l.*,row_number() OVER (ORDER BY l.published_at DESC,l.id) AS rank
     FROM graph_evidence l WHERE l.edge_id=g.id
   ) a
 ) stats
 WHERE ($1 OR (f.enabled AND t.enabled AND f.kind <> 'person' AND t.kind <> 'person'))
 AND `

func scanEdge(row pgx.CollectableRow) (e domain.PublicEdge, err error) {
	err = row.Scan(&e.ID, &e.Type, &e.ValidFrom, &e.ValidTo, &e.Props, &e.Support, &e.Disputed,
		&e.ObservedAt, &e.CreatedAt, &e.UpdatedAt,
		&e.From.ID, &e.From.Key, &e.From.Name, &e.From.Kind, &e.To.ID, &e.To.Key, &e.To.Name, &e.To.Kind,
		&e.PostCount, &e.FirstAt, &e.LatestAt, &e.Evidence)
	return
}

func (s EdgeStore) previews(ctx context.Context, key string, admin bool) ([]domain.EdgePreview, error) {
	rows, err := s.db.Query(ctx, readEdges+`(g.from_entity=$2 OR g.to_entity=$2) ORDER BY stats.latest_at DESC,g.id`, admin, key, false)
	if err != nil {
		return nil, fmt.Errorf("query edges for %s: %w", key, err)
	}
	previews, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.EdgePreview, error) {
		e, err := scanEdge(row)
		if err != nil {
			return domain.EdgePreview{}, err
		}
		p := domain.EdgePreview{EdgeSummary: e.EdgeSummary, Direction: "out", Entity: e.To}
		if e.To.Key == key {
			p.Direction = "in"
			p.Entity = e.From
		}
		if domain.EdgeTypes[e.Type].TwoWay {
			p.Direction = "both"
		}
		return p, nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan edges for %s: %w", key, err)
	}
	return previews, nil
}

func (s EdgeStore) current(ctx context.Context, id string, admin bool) (domain.PublicEdge, error) {
	rows, err := s.db.Query(ctx, readEdges+`g.id=$2`, admin, id, true)
	if err != nil {
		return domain.PublicEdge{}, fmt.Errorf("query edge %s: %w", id, err)
	}
	edge, err := pgx.CollectExactlyOneRow(rows, scanEdge)
	if err != nil {
		return domain.PublicEdge{}, fmt.Errorf("get edge %s: %w", id, err)
	}
	return edge, nil
}

func (s EdgeStore) GetPublic(ctx context.Context, id string) (domain.PublicEdge, error) {
	return s.current(ctx, id, false)
}

// A merge may remove an endpoint. Keep its recorded ID even when no name survives.
const historyQuery = `
 SELECT ` + evidenceJSON + `,a.edge_id::text,a.type,
        a.from_id,coalesce(f.key,''),coalesce(f.name,''),coalesce(f.kind,''),
        a.to_id,coalesce(t.key,''),coalesce(t.name,''),coalesce(t.kind,''),
        a.source_id,a.qualifier,a.recorded_at,a.superseded_at,a.reason
 FROM edge_assertions a
 LEFT JOIN entities f ON f.id=a.from_id
 LEFT JOIN entities t ON t.id=a.to_id
 WHERE `

func (s EdgeStore) history(ctx context.Context, where, ref string) ([]domain.AssertionHistory, error) {
	rows, err := s.db.Query(ctx, historyQuery+where+` ORDER BY a.recorded_at DESC,a.id`, ref)
	if err != nil {
		return nil, fmt.Errorf("query assertion history %s: %w", ref, err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (h domain.AssertionHistory, err error) {
		err = row.Scan(&h.EdgeEvidence, &h.EdgeID, &h.Type,
			&h.From.ID, &h.From.Key, &h.From.Name, &h.From.Kind, &h.To.ID, &h.To.Key, &h.To.Name, &h.To.Kind,
			&h.SourceID, &h.Qualifier, &h.RecordedAt, &h.SupersededAt, &h.Reason)
		return
	})
	if err != nil {
		return nil, fmt.Errorf("scan assertion history %s: %w", ref, err)
	}
	return entries, nil
}

func (s *EdgeStore) GetAdmin(ctx context.Context, id string) (domain.AdminEdge, error) {
	entries, err := s.history(ctx, "a.edge_id=$1", id)
	if err != nil {
		return domain.AdminEdge{}, err
	}

	result := domain.AdminEdge{History: entries}
	edge, err := s.current(ctx, id, true)
	if errors.Is(err, pgx.ErrNoRows) && len(entries) > 0 {
		return result, nil
	}
	if err != nil {
		return domain.AdminEdge{}, err
	}
	result.Current = &edge
	return result, nil
}
