package postgres

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/jackc/pgx/v5"
)

// CaseReader belongs to one repeatable-read investigation snapshot.
type CaseReader struct {
	Tx    pgx.Tx
	Known time.Time
}

// A document-specific attribution overrides the publisher default.
const attribution = ` LEFT JOIN LATERAL (
 SELECT o.publisher,o.independence_group FROM case_origins o
 WHERE ((o.scope='post' AND o.subject=p.id) OR (o.scope='source' AND o.subject=p.source_id))
 AND o.recorded_at <= $2 AND (o.retired_at IS NULL OR o.retired_at > $2)
 ORDER BY o.scope,o.id LIMIT 1) origin ON TRUE `

func (r CaseReader) Text(ctx context.Context, ids, terms, languages []string) ([]domain.CaseDocument, []string, error) {
	var words []string
	for _, term := range terms {
		for _, w := range strings.FieldsFunc(strings.ToLower(term), func(c rune) bool { return !unicode.IsLetter(c) && !unicode.IsNumber(c) }) {
			if len(w) > 2 && !slices.Contains(words, w) {
				words = append(words, w)
			}
		}
	}
	if len(words) == 0 {
		return nil, nil, nil
	}
	rows, err := r.Tx.Query(ctx, `WITH search AS (SELECT to_tsquery('simple',$3) q)
 SELECT p.id::text,coalesce(h.source_id::text,''),h.digest,p.url,h.lang,p.content,coalesce(origin.publisher,''),coalesce(origin.independence_group,''),
 h.revision,h.trusted,h.published_at,h.recorded_at,ts_rank_cd(to_tsvector('simple',p.title||' '||p.content),search.q)
 FROM public_posts p JOIN case_post_versions h ON h.post_id=p.id CROSS JOIN search `+attribution+`
 WHERE h.visible AND h.recorded_at<=$2 AND (h.retired_at IS NULL OR h.retired_at>$2)
 AND h.published_at<=$2 AND h.lang=ANY($4) AND p.raw_revision=h.revision AND h.title_digest=md5(p.title)
 AND h.url_hash=md5(p.url) AND h.source_id IS NOT DISTINCT FROM p.source_id
 AND h.digest=encode(sha256(convert_to(p.content,'UTF8')),'hex')
 AND to_tsvector('simple',p.title||' '||p.content) @@ search.q
 AND (h.companies && $1::uuid[] OR EXISTS (
 SELECT FROM entities e WHERE e.id=ANY($1) AND e.enabled AND e.kind='company' AND e.created_at<=$2
 AND position(lower(e.name) in lower(p.content))>0 AND length(e.name)>2
 AND NOT EXISTS(SELECT FROM changes c WHERE c.kind='entity' AND c.ref=e.id::text AND c.created_at>$2)
 AND NOT EXISTS(SELECT FROM entities x WHERE x.id<>e.id AND lower(x.name)=lower(e.name))))
 ORDER BY h.trusted DESC,13 DESC,h.published_at DESC,p.id LIMIT 101`, ids, r.Known, strings.Join(words, " | "), languages)
	if err != nil {
		return nil, nil, err
	}
	docs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.CaseDocument])
	if err != nil {
		return nil, nil, err
	}
	var flags []string
	if len(docs) > 100 {
		docs = docs[:100]
		flags = append(flags, "text_limit")
	}
	var unavailable bool
	err = r.Tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM case_post_versions h LEFT JOIN public_posts p ON p.id=h.post_id
 WHERE h.companies && $1::uuid[] AND h.visible AND h.recorded_at<=$2 AND (h.retired_at IS NULL OR h.retired_at>$2)
 AND (p.id IS NULL OR p.raw_revision<>h.revision OR h.digest<>encode(sha256(convert_to(p.content,'UTF8')),'hex')))
 OR NOT EXISTS(SELECT FROM case_post_versions WHERE recorded_at<=$2)`, ids, r.Known).Scan(&unavailable)
	if unavailable {
		flags = append(flags, "history_unavailable")
	}
	return docs, flags, err
}

func (r CaseReader) Families(ctx context.Context, id string) ([]domain.CaseFamily, []string, error) {
	rows, err := r.Tx.Query(ctx, `SELECT DISTINCT a.from_id::text,a.to_id::text,a.type FROM edge_assertions a
 WHERE (a.from_id=$1 OR a.to_id=$1) AND a.recorded_at<=$2 AND a.published_at<=$2
 AND (a.superseded_at IS NULL OR a.superseded_at>$2)
 UNION SELECT from_id::text,to_id::text,type FROM verified_research
 WHERE (from_id=$1 OR to_id=$1) AND recorded_at<=$2 AND published_at<=$2
 ORDER BY 3,1,2 LIMIT 101`, id, r.Known)
	if err != nil {
		return nil, nil, err
	}
	type key struct{ from, to, typ string }
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (key, error) {
		var k key
		e := row.Scan(&k.from, &k.to, &k.typ)
		return k, e
	})
	if err != nil {
		return nil, nil, err
	}
	var flags []string
	if len(keys) > 100 {
		keys = keys[:100]
		flags = append(flags, "family_limit")
	}
	var families []domain.CaseFamily
	total := 0
	for _, k := range keys {
		rows, err = r.Tx.Query(ctx, `SELECT a.id::text,a.from_id::text,a.to_id::text,a.type,coalesce(a.qualifier,''),a.post_id::text,a.source_id::text,a.quote,a.body_digest,
 a.post_revision,a.trusted,a.props,a.valid_from,a.valid_to,a.published_at,a.recorded_at,a.statement,
 f.name,f.kind,t.name,t.kind,p.url,p.lang,coalesce(origin.publisher,''),coalesce(origin.independence_group,''),
 CASE WHEN encode(sha256(convert_to(p.content,'UTF8')),'hex')=a.body_digest THEN p.content ELSE '' END
 FROM edge_assertions a JOIN entities f ON f.id=a.from_id JOIN entities t ON t.id=a.to_id
 JOIN public_posts p ON p.id=a.post_id AND p.source_id=a.source_id `+attribution+`
 WHERE a.from_id=$1 AND a.to_id=$3 AND a.type=$4 AND f.enabled AND t.enabled
 AND a.recorded_at<=$2 AND a.published_at<=$2 AND (a.superseded_at IS NULL OR a.superseded_at>$2)
 AND (a.superseded_at IS NOT NULL OR a.body_digest=encode(sha256(convert_to(p.content,'UTF8')),'hex'))
 UNION ALL
 SELECT a.id::text,a.from_id::text,a.to_id::text,a.type,''::text,'research:'||a.raw_id::text,a.domain_id::text,a.quote,a.digest,
 a.revision,true,'{}'::jsonb,NULL::date,NULL::date,a.published_at,a.recorded_at,'assert',
 f.name,f.kind,t.name,t.kind,a.url,a.lang,'','',a.quote
 FROM verified_research a JOIN entities f ON f.id=a.from_id JOIN entities t ON t.id=a.to_id
 WHERE a.from_id=$1 AND a.to_id=$3 AND a.type=$4 AND a.recorded_at<=$2 AND a.published_at<=$2
 ORDER BY 16,1 LIMIT 501`, k.from, r.Known, k.to, k.typ)
		if err != nil {
			return nil, nil, err
		}
		f := domain.CaseFamily{Documents: map[string]domain.CaseDocument{}}
		f.From.ID = k.from
		f.To.ID = k.to
		f.Facts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Assertion, error) {
			var a domain.Assertion
			var d domain.CaseDocument
			err := row.Scan(&a.ID, &a.FromID, &a.ToID, &a.Type, &a.Qualifier, &a.PostID, &a.SourceID, &a.Quote, &a.BodyDigest, &a.PostRevision, &a.Trusted, &a.Props, &a.ValidFrom, &a.ValidTo, &a.PublishedAt, &a.RecordedAt, &a.Statement,
				&f.From.Name, &f.From.Kind, &f.To.Name, &f.To.Kind, &d.URL, &d.Lang, &d.Origin, &d.Group, &d.Content)
			f.Documents[a.ID] = d
			return a, err
		})
		if err != nil {
			return nil, nil, err
		}
		switch {
		case len(f.Facts) > 500:
			flags = append(flags, "assertion_limit")
		case len(f.Facts) == 0:
			flags = append(flags, "identity_or_visibility_gap")
		default:
			total += len(f.Facts)
			if total > 2500 {
				return families, append(flags, "evidence_limit"), nil
			}
			families = append(families, f)
		}
	}
	return families, flags, nil
}
