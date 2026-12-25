package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/dagulv/kharoborathus/internal/core/domain"
)

// Only the operator supplies provider-bound text. Clients select an exact entry.
type Approval struct {
	Instrument int64  `json:"instrument"`
	Company    string `json:"company"`
	Lang       string `json:"lang"`
	Query      string `json:"query"`
}

func Approvals(raw string) (map[string]Approval, error) {
	var list []Approval
	if raw == "" {
		return nil, nil
	}
	invalid := errors.New("invalid RESEARCH_QUERIES")
	if json.Unmarshal([]byte(raw), &list) != nil || len(list) > 10 {
		return nil, invalid
	}
	out := map[string]Approval{}
	key := regexp.MustCompile(`^[\pL\pN_-]{1,100}$`)
	for _, a := range list {
		if a.Instrument <= 0 || !key.MatchString(a.Company) || (a.Lang != "sv" && a.Lang != "en") || strings.TrimSpace(a.Query) == "" || len(a.Query) > 300 || strings.ContainsAny(a.Query, "\r\n\x00") {
			return nil, invalid
		}
		out[domain.CaseHash(a)] = a
	}
	return out, nil
}

func (s *Store) QueueResearch(ctx context.Context, a Approval) (string, error) {
	var id string
	err := s.db.QueryRow(ctx, `INSERT INTO discovery_search_queries(normalized_entity,action,query,research_key,instrument_id,research_lang)
 SELECT $1,'depth',$2,$3,$4,$5 WHERE NOT EXISTS (
 SELECT FROM entities WHERE key=coalesce((SELECT key FROM entity_aliases WHERE alias=$1),$1)
 AND (NOT enabled OR kind <> 'company'))
 ON CONFLICT(research_key) DO UPDATE SET research_key=excluded.research_key RETURNING id`,
		a.Company, a.Query, domain.CaseHash(a), a.Instrument, a.Lang).Scan(&id)
	return id, err
}

func (s *Store) ResearchStatus(ctx context.Context, id string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := s.db.QueryRow(ctx, `SELECT jsonb_build_object('id',q.id,'instrument',instrument_id,'company',normalized_entity,
 'query',query,'lang',research_lang,'created',q.created_at,'searched',searched_at,'attempts',research_attempts,
 'state',CASE WHEN result ? 'kept' THEN 'filtered' WHEN searched_at IS NOT NULL AND result IS NULL THEN 'rejected'
 WHEN q.created_at <= now()-interval '7 days' THEN 'expired'
 WHEN research_attempts>0 AND searched_at IS NULL THEN 'dispatched'
 WHEN research_attempts>=3 THEN 'attempt_limit'
 WHEN NOT coalesce(e.enabled AND e.kind='company',true) THEN 'blocked'
 WHEN searched_at IS NULL THEN 'queued' ELSE 'filtering' END,
 'results',result->'results','keptIndexes',result->'kept',
 'intake',coalesce((SELECT jsonb_agg(jsonb_build_object('url',link.url,'status',coalesce(d.status,'existing'),'rawId',r.id,
 'rawStatus',r.status,'archived',EXISTS(SELECT FROM research_documents h JOIN discovery_search_queries o ON o.id=h.query_id WHERE h.raw_id=r.id AND h.revision=r.revision AND o.instrument_id=q.instrument_id AND o.normalized_entity=q.normalized_entity),'publicPostId',p.id))
 FROM jsonb_array_elements_text(q.result->'urls') link(url)
 LEFT JOIN discovery_posts d ON d.url=link.url LEFT JOIN raw_posts r ON r.discovery_post_id=d.id
 LEFT JOIN public_posts p ON p.url=coalesce(r.url,link.url)),'[]'))
 FROM discovery_search_queries q LEFT JOIN entities e ON e.key=coalesce((SELECT key FROM entity_aliases WHERE alias=q.normalized_entity),q.normalized_entity)
 WHERE q.id=$1 AND research_key IS NOT NULL`, id).Scan(&raw)
	return raw, err
}

// Reserve only after budget checks. Count failed attempts and filter retries too.
func (s *Store) ReserveResearch(ctx context.Context, id string) error {
	var n int
	return s.db.QueryRow(ctx, `UPDATE discovery_search_queries SET research_attempts=research_attempts+1
 WHERE id=$1 AND research_key IS NOT NULL AND research_attempts<3 AND (research_attempts=0 OR searched_at IS NOT NULL) RETURNING research_attempts`, id).Scan(&n)
}

// History is a bounded export for one approved job, including shared links for
// the same issuer only. A revised or blocked document is no longer evidence.
func (s *Store) History(ctx context.Context, id string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := s.db.QueryRow(ctx, `SELECT jsonb_build_object('job',q.id,'query',q.query,
 'company',q.normalized_entity,'instrument',q.instrument_id,'documents',coalesce((
 SELECT jsonb_agg(jsonb_build_object('rawId',h.raw_id,'revision',h.revision,'url',h.url,
 'title',left(h.title,300),'published',h.published_at,'recorded',h.recorded_at,
 'digest',h.digest,'evidence',h.evidence) ORDER BY h.published_at DESC,length(h.body) DESC,h.raw_id)
 FROM discovery_posts d JOIN raw_posts r ON r.discovery_post_id=d.id
 JOIN research_documents h ON h.raw_id=r.id AND h.revision=r.revision
 JOIN discovery_search_queries origin ON origin.id=h.query_id
 WHERE (q.result->'urls') ? d.url AND origin.instrument_id=q.instrument_id
 AND origin.normalized_entity=q.normalized_entity
 AND (NOT EXISTS (SELECT FROM sources s WHERE s.domain_id=h.domain_id) OR EXISTS (SELECT FROM sources s WHERE s.domain_id=h.domain_id AND s.enabled AND s.deleted_at IS NULL))
 ),'[]'))
 FROM discovery_search_queries q LEFT JOIN entities e ON e.key=coalesce((SELECT key FROM entity_aliases WHERE alias=q.normalized_entity),q.normalized_entity)
 WHERE q.id=$1 AND q.research_key IS NOT NULL AND coalesce(e.enabled AND e.kind='company',true)`, id).Scan(&raw)
	return raw, err
}
