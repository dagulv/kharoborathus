package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/dagulv/kharoborathus/internal/core/service/verification"
	"github.com/jackc/pgx/v5"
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
	key := domain.CaseHash(a)
	list := ReleaseList(a.Query)
	// A release list is collected again each day.
	if list {
		key += ":" + time.Now().UTC().Format(time.DateOnly)
	}
	// A rejected list is retried the same day.
	err := s.db.QueryRow(ctx, `INSERT INTO discovery_search_queries AS q(normalized_entity,action,query,research_key,instrument_id,research_lang)
 SELECT $1,'depth',$2,$3,$4,$5 WHERE NOT EXISTS (
 SELECT FROM entities WHERE key=coalesce((SELECT key FROM entity_aliases WHERE alias=$1),$1)
 AND (NOT enabled OR kind <> 'company'))
 ON CONFLICT(research_key) DO UPDATE SET searched_at=CASE WHEN $6 AND q.result IS NULL THEN NULL ELSE q.searched_at END RETURNING id`,
		a.Company, a.Query, key, a.Instrument, a.Lang, list).Scan(&id)
	return id, err
}

// ReleaseOrigin reports whether the job's query is a registered origin of its issuer.
func (s *Store) ReleaseOrigin(ctx context.Context, id string) (ok bool, err error) {
	if err = s.db.QueryRow(ctx, `SELECT EXISTS (SELECT FROM discovery_search_queries q
 JOIN research_registry g ON g.active AND g.expires_at>now()
 CROSS JOIN LATERAL jsonb_array_elements(g.snapshot->'Issuers') i
 WHERE q.id=$1 AND i->>'instrument'=q.instrument_id::text AND i->>'company'=q.normalized_entity
 AND i->'Origins' ? q.query)`, id).Scan(&ok); err != nil {
		return false, fmt.Errorf("err get release origin: %w", err)
	}
	return ok, nil
}

// The links a release list gave, which are private.
const ListLinks = `discovery_posts p
	JOIN discovery_search_queries q ON q.id = p.discovery_search_query_id
	WHERE p.from_post_id IS NULL AND q.research_key IS NOT NULL AND q.query LIKE 'https://%'`

// ClaimKnown and ResearchStatus share these. Both read the search query as q.
const (
	// The stored posts behind link.url. Only a list matches the stored address.
	KnownPosts = `(
  SELECT id,url,revision,status,discovery_post_id FROM raw_posts WHERE url=link.url AND q.query LIKE 'https://%'
  UNION ALL
  SELECT m.id,m.url,m.revision,m.status,m.discovery_post_id FROM discovery_posts d JOIN raw_posts m ON m.discovery_post_id=d.id WHERE d.url=link.url)`

	// Whether the stored post r may be read for q, apart from the company, documents and attempts.
	// A list's own post was read when it was fetched, unless its address led to a stored post.
	KnownReadable = `q.research_key IS NOT NULL AND q.query LIKE 'https://%' AND q.created_at>now()-interval '7 days'
 AND r.status<>'pending'
 AND (r.status='duplicate' OR NOT EXISTS (SELECT FROM (SELECT p.id,q.instrument_id FROM ` + ListLinks + `) own
  WHERE own.id=r.discovery_post_id AND own.instrument_id=q.instrument_id))`

	// Whether the list q starts over with the attempts in k, which ended before it was made.
	KnownStartsOver = `q.created_at>k.next_attempt_at`
)

// An item's known is pending while ClaimKnown can still read its stored post, and failed when it cannot.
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
 'rawStatus',r.status,'archived',coalesce(r.archived,false),'known',coalesce(r.known,''),'publicPostId',p.id))
 FROM jsonb_array_elements_text(q.result->'urls') link(url)
 LEFT JOIN discovery_posts d ON d.url=link.url
 LEFT JOIN LATERAL (SELECT r.id,r.url,r.status,s.archived,s.known FROM `+KnownPosts+` r
  LEFT JOIN research_documents h ON h.raw_id=r.id AND h.revision=r.revision
  LEFT JOIN discovery_search_queries o ON o.id=h.query_id
  LEFT JOIN known_releases k ON k.instrument_id=q.instrument_id AND k.raw_id=r.id AND k.revision=r.revision
  CROSS JOIN LATERAL (SELECT coalesce(o.instrument_id=q.instrument_id AND o.normalized_entity=q.normalized_entity,false) AS archived) own
  CROSS JOIN LATERAL (SELECT own.archived,CASE
   WHEN own.archived OR NOT (coalesce(e.enabled AND e.kind='company',true) AND `+KnownReadable+`) THEN ''
   WHEN h.raw_id IS NOT NULL THEN 'failed'
   WHEN `+KnownStartsOver+` THEN 'pending'
   WHEN k.failed IS NOT NULL OR (k.attempts>=3 AND k.next_attempt_at<=now()) THEN 'failed'
   ELSE 'pending' END AS known) s
  ORDER BY s.archived DESC,'pending' IN (r.status,s.known) DESC,r.url=link.url DESC,r.id LIMIT 1) r ON true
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
// Ten documents from offset, plus the total.
func (s *Store) History(ctx context.Context, id string, offset int) (json.RawMessage, error) {
	var raw json.RawMessage
	// One snapshot for the export and the issuer's own documents.
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT jsonb_build_object('job',q.id,'query',q.query,
 'company',q.normalized_entity,'instrument',q.instrument_id,'total',page.total,'documents',page.documents)
 FROM discovery_search_queries q LEFT JOIN entities e ON e.key=coalesce((SELECT key FROM entity_aliases WHERE alias=q.normalized_entity),q.normalized_entity)
 CROSS JOIN LATERAL (
 SELECT count(*) AS total, coalesce(to_jsonb((array_agg(jsonb_build_object('rawId',h.raw_id,'revision',h.revision,'url',h.url,
 'title',left(h.title,300),'published',h.published_at,'recorded',h.recorded_at,
 'digest',h.digest,'evidence',h.evidence) ORDER BY h.published_at DESC,length(h.body) DESC,h.raw_id))[$2::int+1:$2::int+10]),'[]') AS documents
 FROM raw_posts r JOIN research_documents h ON h.raw_id=r.id AND h.revision=r.revision
 JOIN discovery_search_queries origin ON origin.id=h.query_id
 LEFT JOIN discovery_posts d ON d.id=r.discovery_post_id
 WHERE ((q.result->'urls') ? d.url OR (q.query LIKE 'https://%' AND (q.result->'urls') ? r.url))
 AND origin.instrument_id=q.instrument_id
 AND origin.normalized_entity=q.normalized_entity
 AND (NOT EXISTS (SELECT FROM sources s WHERE s.domain_id=h.domain_id) OR EXISTS (SELECT FROM sources s WHERE s.domain_id=h.domain_id AND s.enabled AND s.deleted_at IS NULL))
 ) page
 WHERE q.id=$1 AND q.research_key IS NOT NULL AND coalesce(e.enabled AND e.kind='company',true)`, id, offset).Scan(&raw); err != nil {
			return fmt.Errorf("err get history: %w", err)
		}
		var err error
		raw, err = markPublishedRoles(ctx, tx, id, raw)
		return err
	})
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// markPublishedRoles flags executive roles that also appear under the issuer's
// registered origins. Anything uncertain stays false.
func markPublishedRoles(ctx context.Context, tx pgx.Tx, id string, raw json.RawMessage) (json.RawMessage, error) {
	var history map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&history); err != nil {
		return nil, fmt.Errorf("err decode history: %w", err)
	}
	var roles []map[string]any
	documents, _ := history["documents"].([]any)
	for _, d := range documents {
		document, _ := d.(map[string]any)
		evidence, _ := document["evidence"].(map[string]any)
		relations, _ := evidence["relations"].([]any)
		for _, r := range relations {
			relation, ok := r.(map[string]any)
			if !ok || (relation["type"] != "employed_by" && relation["type"] != "board_member_of") {
				continue
			}
			relation["issuerPublished"] = false
			roles = append(roles, relation)
		}
	}
	if len(roles) == 0 {
		return raw, nil
	}

	var issuer struct {
		Company, Ticker, Name string
		Origins               []string
	}
	err := tx.QueryRow(ctx, `SELECT i FROM discovery_search_queries q
 JOIN research_registry g ON g.active AND g.expires_at>now()
 CROSS JOIN LATERAL jsonb_array_elements(g.snapshot->'Issuers') i
 WHERE q.id=$1 AND i->>'instrument'=q.instrument_id::text AND i->>'company'=q.normalized_entity`, id).Scan(&issuer)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("err get issuer origins: %w", err)
	}

	rows, err := tx.Query(ctx, `SELECT h.url,h.evidence->'relations' FROM discovery_search_queries q
 JOIN discovery_search_queries origin ON origin.instrument_id=q.instrument_id AND origin.normalized_entity=q.normalized_entity
 JOIN research_documents h ON h.query_id=origin.id
 JOIN raw_posts r ON r.id=h.raw_id AND r.revision=h.revision
 WHERE q.id=$1
 AND (NOT EXISTS (SELECT FROM sources s WHERE s.domain_id=h.domain_id) OR EXISTS (SELECT FROM sources s WHERE s.domain_id=h.domain_id AND s.enabled AND s.deleted_at IS NULL))`, id)
	if err != nil {
		return nil, fmt.Errorf("err get issuer documents: %w", err)
	}
	var url string
	var relations []struct{ From, To, Type string }
	isIssuer := func(s string) bool {
		return verification.IssuerName(s, issuer.Company, issuer.Ticker, issuer.Name)
	}
	_, err = pgx.ForEachRow(rows, []any{&url, &relations}, func() error {
		if !slices.ContainsFunc(issuer.Origins, func(o string) bool { return verification.Origin(url, o) }) {
			return nil
		}
		for _, published := range relations {
			for _, role := range roles {
				from, _ := role["from"].(string)
				to, _ := role["to"].(string)
				sameOrg := to != "" && strings.EqualFold(to, published.To) || isIssuer(to) && isIssuer(published.To)
				if from != "" && sameOrg && role["type"] == published.Type && strings.EqualFold(from, published.From) {
					role["issuerPublished"] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("err read issuer documents: %w", err)
	}

	out, err := json.Marshal(history)
	if err != nil {
		return nil, fmt.Errorf("err encode history: %w", err)
	}
	return out, nil
}
