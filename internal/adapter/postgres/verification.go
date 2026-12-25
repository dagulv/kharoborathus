package postgres

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrVerification = errors.New("identity or evidence could not be verified")
var executiveRole = regexp.MustCompile(`\b(vd|ceo)\b`)
var verificationKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,99}$`)

func reference(s string) bool {
	u, err := url.Parse(s)
	return err == nil && len(s) <= 1000 && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

// Caller holds the sorted entity locks. Do not silently adopt a colliding
// key, alias, homonym, disabled node or identity of another kind.
func verifiedNode(ctx context.Context, tx pgx.Tx, key, name, kind string) error {
	if !verificationKey.MatchString(key) || strings.TrimSpace(name) == "" || len(name) > 150 {
		return ErrVerification
	}
	var conflict bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM entity_aliases WHERE alias=$1)
 OR EXISTS(SELECT FROM entities WHERE lower(name)=lower($2) AND key<>$1)
 OR EXISTS(SELECT FROM entity_terms WHERE lower(term)=lower($2) AND key<>$1)`, key, name).Scan(&conflict); err != nil {
		return err
	}
	if conflict {
		return ErrVerification
	}
	var id, status string
	err := tx.QueryRow(ctx, `SELECT id::text,status FROM entities WHERE key=$1 AND enabled AND kind=$2 AND lower(name)=lower($3) FOR UPDATE`, key, kind, name).Scan(&id, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `INSERT INTO entities(key,name,kind,status) VALUES($1,$2,$3,'active') ON CONFLICT DO NOTHING RETURNING id::text`, key, name, kind).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrVerification
		}
		if err != nil {
			return err
		}
		return record(ctx, tx, domain.ChangeEntity, domain.OpCreated, id)
	}
	if err != nil || status == "active" {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE entities SET status='active' WHERE key=$1`, key); err != nil {
		return err
	}
	return record(ctx, tx, domain.ChangeEntity, domain.OpUpdated, id)
}

func (s *EntityStore) VerifyIssuer(ctx context.Context, v domain.RegistryIssuer, d domain.DirectoryIdentity) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return verifyIssuer(ctx, tx, v, d, nil) })
}
func verifyIssuer(ctx context.Context, tx pgx.Tx, v domain.RegistryIssuer, d domain.DirectoryIdentity, decision *string) error {
	if v.Instrument != d.Instrument || v.Instrument <= 0 || v.ISIN != d.ISIN || v.Ticker != d.Ticker || !tickerFormat.MatchString(v.Ticker) || !reference(v.RegistryURL) || strings.TrimSpace(d.Source) == "" || len(d.Source) > 500 {
		return ErrVerification
	}
	keys := []IdentifierKey{{Scheme: "isin", Value: v.ISIN}, {Scheme: "orgnr", Namespace: "SE", Value: v.OrgNr}}
	for i, k := range keys {
		n, err := k.normalize()
		if err != nil {
			return ErrVerification
		}
		keys[i] = n
	}

	if err := lockEntity(ctx, tx, v.Company); err != nil {
		return err
	}
	if err := verifiedNode(ctx, tx, v.Company, v.Name, "company"); err != nil {
		return err
	}
	for _, k := range keys {
		if err := PutIdentifier(ctx, tx, Identifier{Key: k, Entity: v.Company, Source: v.RegistryURL, Verified: true}); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO verified_issuers(instrument,company,isin,orgnr,ticker,registry_url,directory_source,decision_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`, v.Instrument, v.Company, v.ISIN, keys[1].Value, v.Ticker, v.RegistryURL, d.Source, decision)
	if err != nil {
		return err
	}
	var ok bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM verified_issuers WHERE instrument=$1 AND company=$2 AND isin=$3 AND orgnr=$4 AND ticker=$5 AND registry_url=$6)`, v.Instrument, v.Company, v.ISIN, keys[1].Value, v.Ticker, v.RegistryURL).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrVerification
	}
	if decision != nil {
		_, err = tx.Exec(ctx, "UPDATE verified_issuers SET decision_id=$2 WHERE instrument=$1 AND decision_id IS NOT NULL", v.Instrument, *decision)
	}
	return err
}

// Only approved, source-specific roles. In particular no inferred ownership,
// subscription commitments, guarantees, anonymous buyers or completed deals.
func reviewedEndpoints(r domain.RelationReview, company, ticker, name string) (family, string, string, error) {
	issuer := func(s string) bool {
		return strings.EqualFold(s, ticker) || strings.EqualFold(s, name) || strings.EqualFold(s, ticker+" Aktiebolag") || strings.EqualFold(s, strings.ReplaceAll(company, "_", " "))
	}
	var zero family
	if issuer(r.From) == issuer(r.To) || r.CounterpartyKey == company {
		return zero, "", "", ErrVerification
	}
	other := r.From
	if issuer(other) {
		other = r.To
	}
	if !strings.Contains(r.Quote, other) || len(strings.TrimSpace(other)) < 2 || strings.ContainsAny(r.Quote, "@\r\n") {
		return zero, "", "", ErrVerification
	}
	q := strings.ToLower(r.Quote)
	kind := "company"
	from, to := r.CounterpartyKey, company
	if issuer(r.From) && r.Type != "partners_with" {
		return zero, "", "", ErrVerification
	}
	switch r.Type {
	case "certified_adviser_for":
		if !strings.Contains(q, "certified adviser") && !strings.Contains(q, "certified advisor") {
			return zero, "", "", ErrVerification
		}
	case "issuing_agent_for":
		if !strings.Contains(q, "emissionsinstitut") && !strings.Contains(q, "issuing agent") {
			return zero, "", "", ErrVerification
		}
	case "partners_with":
		if strings.Contains(q, "adviser") || strings.Contains(q, "emissionsinstitut") || (!strings.Contains(q, "samarbet") && !strings.Contains(q, "partner") && !strings.Contains(q, "collaborat")) {
			return zero, "", "", ErrVerification
		}
		from, to = domain.SortTwoWay(r.Type, from, to)
	case "employed_by":
		kind = "person"
		if !executiveRole.MatchString(q) {
			return zero, "", "", ErrVerification
		}
	default:
		return zero, "", "", ErrVerification
	}
	return family{from, r.Type, to}, other, kind, nil
}

func (s *EntityStore) PromoteResearch(ctx context.Context, r domain.RelationReview) (string, error) {
	var edge string
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		return promote(ctx, tx, r, nil, &edge)
	})
	return edge, err
}
func promote(ctx context.Context, tx pgx.Tx, r domain.RelationReview, decision *string, edge *string) error {
	if uuid.Validate(r.RawID) != nil || r.Revision < 1 || len(r.Digest) != 64 || (decision == nil && !reference(r.ReviewURL)) || !verificationKey.MatchString(r.CounterpartyKey) {
		return ErrVerification
	}

	var company, ticker, name string
	// The admin selects an existing immutable proposal. Never accept a
	// caller-supplied claim without a current, independently reviewed source.
	err := tx.QueryRow(ctx, `SELECT v.company,v.ticker,e.name
 FROM research_documents h JOIN raw_posts p ON p.id=h.raw_id AND p.revision=h.revision
 JOIN discovery_search_queries q ON q.id=h.query_id
 JOIN current_issuers v ON v.instrument=q.instrument_id AND v.company=q.normalized_entity
 JOIN entities e ON e.key=v.company AND e.enabled AND e.kind='company' AND e.status='active'
 WHERE h.raw_id=$1 AND h.revision=$2 AND h.digest=$3 AND h.url<>$4 AND h.url LIKE 'https://%'
 AND h.published_at<=now() AND position($5 in h.body)>0
 AND EXISTS(SELECT FROM jsonb_array_elements(h.evidence->'relations') x
 WHERE x->>'quote'=$5 AND x->>'from'=$6 AND x->>'to'=$7 AND x->>'type'=$8)
 AND (NOT EXISTS(SELECT FROM sources s WHERE s.domain_id=h.domain_id)
 OR EXISTS(SELECT FROM sources s WHERE s.domain_id=h.domain_id AND s.enabled AND s.deleted_at IS NULL))
 FOR SHARE OF p,h`, r.RawID, r.Revision, r.Digest, r.ReviewURL, r.Quote, r.From, r.To, r.Type).Scan(&company, &ticker, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrVerification
	}
	if err != nil {
		return err
	}
	k, other, kind, err := reviewedEndpoints(r, company, ticker, name)
	if err != nil {
		return err
	}
	keys := []string{company, r.CounterpartyKey}
	slices.Sort(keys)
	for _, key := range keys {
		if err := lockEntity(ctx, tx, key); err != nil {
			return err
		}
	}
	if err := verifiedNode(ctx, tx, r.CounterpartyKey, other, kind); err != nil {
		return err
	}
	b, err := beginGraph(ctx, tx, []family{k})
	if err != nil {
		return err
	}
	err = tx.QueryRow(ctx, `INSERT INTO edges(from_entity,type,to_entity,relation_key,observed_at,props)
 SELECT $1,$2,$3,'reviewed-research',published_at,'{"origin":"research"}'::jsonb
 FROM research_documents WHERE raw_id=$4 AND revision=$5
 ON CONFLICT(from_entity,type,to_entity,relation_key) DO UPDATE SET observed_at=greatest(edges.observed_at,excluded.observed_at)
 RETURNING id::text`, k.From, k.Type, k.To, r.RawID, r.Revision).Scan(edge)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO research_promotions(edge_id,raw_id,revision,digest,quote,review_url,decision_id)
 VALUES($1,$2,$3,$4,$5,nullif($6,''),$7) ON CONFLICT(edge_id,raw_id,revision) DO UPDATE SET decision_id=excluded.decision_id,quote=excluded.quote,review_url=excluded.review_url WHERE research_promotions.decision_id IS NOT NULL`, *edge, r.RawID, r.Revision, r.Digest, r.Quote, r.ReviewURL, decision)
	if err != nil {
		return err
	}
	b.edges = append(b.edges, *edge)
	return b.finish()
}
