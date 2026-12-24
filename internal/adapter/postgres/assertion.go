package postgres

import (
	"fmt"
	"strings"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const assertionQuery = `SELECT a.id::text,coalesce(a.edge_id::text,''),a.from_id::text,a.to_id::text,
 a.type,coalesce(a.qualifier,''),a.post_id::text,a.source_id::text,a.quote,a.statement,coalesce(a.reason,''),a.body_digest,
 a.post_revision,a.trusted,a.props,a.valid_from,a.valid_to,a.published_at,a.recorded_at,a.superseded_at
 FROM edge_assertions a JOIN entities f ON f.id=a.from_id JOIN entities t ON t.id=a.to_id
 LEFT JOIN edges g ON g.id=a.edge_id
 WHERE f.key=$1 AND a.type=$2 AND t.key=$3 `

func (b *graphBatch) load(k family) ([]domain.Assertion, error) {
	rows, err := b.tx.Query(b.ctx, assertionQuery+` AND a.superseded_at IS NULL ORDER BY g.created_at,g.id,a.id`, k.From, k.Type, k.To)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.Assertion])
}

func (b *graphBatch) restore(k family, postID, digest, body string) ([]domain.Assertion, error) {
	rows, err := b.tx.Query(b.ctx, assertionQuery+` AND a.post_id=$4 AND a.reason='hidden' AND a.body_digest=$5
 AND f.enabled AND t.enabled AND a.superseded_at=(SELECT max(superseded_at) FROM edge_assertions WHERE post_id=$4)
 AND NOT EXISTS(SELECT 1 FROM edge_assertions n WHERE n.post_id=$4 AND n.recorded_at>=a.superseded_at AND n.recorded_at<$6)`, k.From, k.Type, k.To, postID, digest, b.at)
	if err != nil {
		return nil, err
	}
	facts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.Assertion])
	if err != nil || len(facts) == 0 {
		return nil, err
	}
	var from, to string
	if err := b.tx.QueryRow(b.ctx, "SELECT f.kind,t.kind FROM entities f, entities t WHERE f.key=$1 AND t.key=$2", k.From, k.To).Scan(&from, &to); err != nil {
		return nil, err
	}
	var result []domain.Assertion
	for _, a := range facts {
		if domain.EdgeTypes[k.Type].Allows(from, to) && strings.Contains(body, a.Quote) {
			a.ID = uuid.NewString()
			a.SupersededAt = nil
			a.Reason = ""
			result = append(result, a)
		}
	}
	return result, nil
}

func (b *graphBatch) retire(a domain.Assertion, reason string) error {
	tag, err := b.tx.Exec(b.ctx, `UPDATE edge_assertions SET superseded_at=$2,reason=$3 WHERE id=$1 AND superseded_at IS NULL`, a.ID, b.at, reason)
	if err != nil {
		return fmt.Errorf("err withdraw assertion: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrGraphRetry
	}
	b.assertions = append(b.assertions, a.ID)
	return nil
}

func (b *graphBatch) insert(k family, a domain.Assertion) error {
	tag, err := b.tx.Exec(b.ctx, `INSERT INTO edge_assertions
 (id,edge_id,from_id,to_id,type,qualifier,post_id,post_revision,body_digest,source_id,trusted,quote,statement,props,valid_from,valid_to,published_at,recorded_at,reason)
 SELECT $1,NULLIF($2,'')::uuid,f.id,t.id,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,NULLIF($17,'')
 FROM entities f, entities t WHERE f.key=$18 AND t.key=$19`, a.ID, a.EdgeID, k.Type, a.Qualifier, a.PostID, a.PostRevision, a.BodyDigest, a.SourceID, a.Trusted, a.Quote, a.Statement, a.Props, a.ValidFrom, a.ValidTo, a.PublishedAt, b.at, a.Reason, k.From, k.To)
	if err != nil {
		return fmt.Errorf("err insert assertion: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrGraphRetry
	}
	b.assertions = append(b.assertions, a.ID)
	return nil
}

func (b *graphBatch) save(k family, p domain.Projection) error {
	_, err := b.tx.Exec(b.ctx, `INSERT INTO edges AS e(id,from_entity,type,to_entity,relation_key,valid_from,valid_to,props,support,disputed,observed_at,created_at,updated_at)
 VALUES($1,$2,$3,$4,$1::uuid::text,$5,$6,$7,$8,$9,$10,$11,$11)
 ON CONFLICT(id) DO UPDATE SET from_entity=$2,to_entity=$4,valid_from=$5,valid_to=$6,props=$7,support=$8,disputed=$9,observed_at=$10,updated_at=$11
 WHERE (e.from_entity,e.to_entity,e.valid_from,e.valid_to,e.props,e.support,e.disputed,e.observed_at)
 IS DISTINCT FROM (excluded.from_entity,excluded.to_entity,excluded.valid_from,excluded.valid_to,excluded.props,excluded.support,excluded.disputed,excluded.observed_at)`,
		p.EdgeID, k.From, k.Type, k.To, p.ValidFrom, p.ValidTo, p.Props, p.Support, p.Disputed, p.ObservedAt, b.at)
	if err != nil {
		return fmt.Errorf("err save edge: %w", err)
	}
	b.edges = append(b.edges, p.EdgeID)
	return nil
}

// Membership can change on a backfill or a merge. Version those links before
// translating the projector's support IDs to their final stored versions.
func (b *graphBatch) project(k family, prior, facts []domain.Assertion) error {
	oldEdges := map[string]bool{}
	old := map[string]domain.Assertion{}
	for _, a := range prior {
		old[a.ID] = a
		if a.EdgeID != "" {
			oldEdges[a.EdgeID] = true
		}
	}
	seen := map[string]string{}
	duplicates := map[string]string{}
	unique := make([]domain.Assertion, 0, len(facts))
	for _, a := range facts {
		key := assertionKey(a)
		if first := seen[key]; first != "" {
			if _, exists := old[a.ID]; exists {
				duplicates[a.EdgeID] = first
				if err := b.retire(a, "duplicate"); err != nil {
					return err
				}
			}
			continue
		}
		seen[key] = a.ID
		unique = append(unique, a)
	}
	projections := domain.ProjectFamily(unique)
	assigned := map[string]string{}
	for i, p := range projections {
		id := p.EdgeID
		if id == "" {
			id = uuid.NewString()
			projections[i].EdgeID = id
		}
		delete(oldEdges, id)
		for _, aid := range p.Members {
			assigned[aid] = id
		}
	}
	for losing, first := range duplicates {
		if id := assigned[first]; oldEdges[losing] && id != "" {
			b.merged[losing] = id
		}
	}
	successors := map[string]string{}
	for _, a := range unique {
		id := assigned[a.ID]
		if original, exists := old[a.ID]; exists {
			if original.EdgeID == id && original.FromID == a.FromID && original.ToID == a.ToID {
				continue
			}
			if err := b.retire(original, "reassigned"); err != nil {
				return err
			}
			if oldEdges[original.EdgeID] && id != "" {
				b.merged[original.EdgeID] = id
			}
			next := uuid.NewString()
			successors[a.ID] = next
			a.ID = next
		}
		if id == "" && !a.Trusted {
			continue
		}
		a.EdgeID = id
		a.Reason = ""
		if id == "" {
			a.Reason = "unresolved"
		}
		if err := b.insert(k, a); err != nil {
			return err
		}
	}
	for _, p := range projections {
		for field, id := range p.Support {
			if next := successors[id]; next != "" {
				p.Support[field] = next
			}
		}
		if err := b.save(k, p); err != nil {
			return err
		}
	}
	for id := range oldEdges {
		if _, err := b.tx.Exec(b.ctx, "DELETE FROM edges WHERE id=$1", id); err != nil {
			return err
		}
		b.edges = append(b.edges, id)
	}
	return nil
}
