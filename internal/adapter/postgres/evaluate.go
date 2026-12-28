package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dagulv/kharoborathus/internal/core/domain"
	policy "github.com/dagulv/kharoborathus/internal/core/service/verification"
	"github.com/jackc/pgx/v5"
)

type Binding struct {
	domain.RegistryIssuer
	Origins []string
	Parties []struct{ Key, Name, Kind, URL string }
}
type Registry struct {
	Observed   time.Time
	MaxAgeDays int
	Issuers    []Binding
}

func (s *EntityStore) ImportRegistry(ctx context.Context, data []byte) error {
	var r Registry
	if json.Unmarshal(data, &r) != nil || r.Observed.After(time.Now()) || r.MaxAgeDays < 1 || r.MaxAgeDays > 365 || len(r.Issuers) == 0 {
		return ErrVerification
	}
	expires := r.Observed.AddDate(0, 0, r.MaxAgeDays)
	if !expires.After(time.Now()) {
		return ErrVerification
	}
	seen := map[int64]bool{}
	stocks := map[string]bool{}
	origins := map[string]string{}
	for _, v := range r.Issuers {
		if v.Instrument < 1 || seen[v.Instrument] || stocks[v.ISIN] || !verificationKey.MatchString(v.Company) || !tickerFormat.MatchString(v.Ticker) || !policy.Reference(v.RegistryURL) || strings.TrimSpace(v.Name) == "" {
			return ErrVerification
		}
		seen[v.Instrument] = true
		stocks[v.ISIN] = true
		for _, k := range []IdentifierKey{{Scheme: "isin", Value: v.ISIN}, {Scheme: "orgnr", Namespace: "SE", Value: v.OrgNr}} {
			if _, e := k.normalize(); e != nil {
				return ErrVerification
			}
		}
		for _, o := range v.Origins {
			if owner := origins[o]; owner != "" && owner != v.Company {
				return ErrVerification
			}
			origins[o] = v.Company
			u, e := url.Parse(o)
			if e != nil || !policy.Reference(o) || o != "https://"+u.Host+u.EscapedPath() || strings.HasSuffix(o, "/") || strings.Contains(o, "..") {
				return ErrVerification
			}
		}
		keys := map[string]bool{}
		for _, p := range v.Parties {
			if !verificationKey.MatchString(p.Key) || p.Key == v.Company || keys[p.Key] || !policy.Reference(p.URL) || p.Name == "" || (p.Kind != "company" && p.Kind != "person") {
				return ErrVerification
			}
			keys[p.Key] = true
		}
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, "LOCK TABLE research_registry IN EXCLUSIVE MODE"); e != nil {
			return e
		}
		var newer bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM research_registry WHERE active AND (snapshot->>'Observed')::timestamptz>$1)", r.Observed).Scan(&newer); err != nil {
			return err
		}
		if newer {
			return ErrVerification
		}
		if _, e := tx.Exec(ctx, "UPDATE research_registry SET active=false WHERE active"); e != nil {
			return e
		}
		_, e := tx.Exec(ctx, `INSERT INTO research_registry(digest,snapshot,expires_at) VALUES($1,$2,$3) ON CONFLICT(digest) DO UPDATE SET active=true`, domain.CaseHash(r), r, expires)
		return e
	})
}

type assessment struct {
	Input              domain.Evaluation
	Binding            Binding
	Proposal           domain.RelationReview
	URL, Date, Context string
	Candidates         []string
	Conflicts          []string
}

func registry(ctx context.Context, tx pgx.Tx, in domain.Evaluation, legacy domain.RegistryIssuer) (Binding, *string, string, error) {
	var digest string
	var fresh bool
	var v Binding
	err := tx.QueryRow(ctx, `SELECT digest,expires_at>now(),i FROM research_registry CROSS JOIN LATERAL jsonb_array_elements(snapshot->'Issuers') i WHERE active AND i->>'instrument'=$1::bigint::text`, in.Instrument).Scan(&digest, &fresh, &v)
	if errors.Is(err, pgx.ErrNoRows) {
		if legacy.Instrument > 0 {
			return Binding{RegistryIssuer: legacy}, nil, "", nil
		}
		return v, nil, "insufficient", nil
	}
	if err != nil {
		return v, nil, "", err
	}
	if !fresh {
		return v, &digest, "insufficient", nil
	}
	if legacy.Instrument > 0 && legacy != v.RegistryIssuer {
		return v, &digest, "conflicting", nil
	}
	return v, &digest, "", nil
}

const (
	decisionColumns  = `id,fingerprint,coalesce(edge_id::text,''),resolution IS NOT NULL,CASE resolution WHEN 'accept' THEN 'verified' WHEN 'reject' THEN 'rejected' ELSE outcome END,reason`
	currentRelations = `FROM research_decisions WHERE instrument=$1 AND fact<>'issuer' AND superseded_at IS NULL`
)

func decide(ctx context.Context, tx pgx.Tx, fact string, a assessment, reg *string, out, reason string, extra any) (domain.Decision, error) {
	d := domain.Decision{Outcome: out, Reason: reason, Fingerprint: domain.CaseHash([]any{policy.Version, a, reg, out, reason, extra})}
	var old, fp string
	err := tx.QueryRow(ctx, `SELECT `+decisionColumns+` FROM research_decisions WHERE instrument=$1 AND fact=$2 AND superseded_at IS NULL FOR UPDATE`, a.Input.Instrument, fact).Scan(&old, &fp, &d.Edge, &d.Human, &d.Outcome, &d.Reason)
	if err == nil && fp == d.Fingerprint {
		d.ID = old
		d.Reused = true
		return d, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return d, err
	}
	if old != "" {
		if _, err = tx.Exec(ctx, "UPDATE research_decisions SET superseded_at=now() WHERE id=$1", old); err != nil {
			return d, err
		}
	}
	if d.Edge != "" {
		if _, e := syncGraphChanges(ctx, tx, []string{d.Edge}, []string{}, nil); e != nil {
			return d, e
		}
	}
	d.Edge = ""
	d.Human = false
	d.Outcome = out
	d.Reason = reason
	err = tx.QueryRow(ctx, `INSERT INTO research_decisions(instrument,fact,fingerprint,policy,outcome,reason,evidence,registry,previous) VALUES($1,$2,$3,$4,$5,$6,$7,$8,nullif($9,'')::uuid) RETURNING id`, a.Input.Instrument, fact, d.Fingerprint, policy.Version, out, reason, a, reg, old).Scan(&d.ID)
	return d, err
}

func (s *EntityStore) Evaluate(ctx context.Context, in domain.Evaluation, legacy domain.RegistryIssuer, relations bool) (out []domain.Decision, err error) {
	if in.Instrument <= 0 || !verificationKey.MatchString(in.Company) {
		return nil, ErrVerification
	}
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.Serializable}, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", in.Instrument); e != nil {
			return e
		}
		v, reg, state, e := registry(ctx, tx, in, legacy)
		if e != nil {
			return e
		}
		if relations {
			if len(in.Alternatives) > 1 {
				var chosen string
				if e = tx.QueryRow(ctx, "SELECT candidate FROM research_decisions WHERE instrument=$1 AND fact='issuer' AND resolution='accept' AND superseded_at IS NULL", in.Instrument).Scan(&chosen); e != nil {
					return e
				}
				for _, row := range in.Alternatives {
					if domain.CaseHash(row) == chosen {
						in.DirectoryIdentity = row
					}
				}
			}
			if state != "" || in.ISIN != v.ISIN || in.Ticker != v.Ticker || in.Source == "" {
				return ErrVerification
			}
			out, e = assessRelations(ctx, tx, in, v, reg)
			return e
		}
		if state == "" {
			switch {
			case len(in.Alternatives) > 1:
				state = "ambiguous"
			case in.Source == "" || in.ISIN == "" || in.Ticker == "":
				state = "insufficient"
			case in.ExpectedTicker != "" && in.ExpectedTicker != v.Ticker || in.ExpectedISIN != "" && in.ExpectedISIN != v.ISIN:
				state = "conflicting"
			case in.Company != v.Company || in.Ticker != v.Ticker || in.ISIN != v.ISIN:
				state = "conflicting"
			default:
				state = "verified"
			}
		}
		a := assessment{Input: in, Binding: v}
		for _, candidate := range in.Alternatives {
			a.Candidates = append(a.Candidates, domain.CaseHash(candidate))
		}
		if state == "verified" {
			var disabled bool
			if e = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM entities WHERE key=$1 AND NOT enabled)", in.Company).Scan(&disabled); e != nil {
				return e
			}
			if disabled {
				state = "rejected"
			}
		}

		// A failed activation must not supersede an earlier exception or record
		// a transient verified verdict. Roll the decision back with the write.
		var d domain.Decision
		e = pgx.BeginFunc(ctx, tx, func(t pgx.Tx) error {
			var err error
			d, err = decide(ctx, t, "issuer", a, reg, state, "directory_"+state, nil)
			if err != nil || d.Outcome != "verified" {
				return err
			}
			if d.Human && len(in.Alternatives) > 1 {
				var selected string
				if err = t.QueryRow(ctx, "SELECT candidate FROM research_decisions WHERE id=$1", d.ID).Scan(&selected); err != nil {
					return err
				}
				for _, row := range in.Alternatives {
					if domain.CaseHash(row) == selected {
						in.DirectoryIdentity = row
					}
				}
			}
			return verifyIssuer(ctx, t, v.RegistryIssuer, in.DirectoryIdentity, &d.ID)
		})
		if errors.Is(e, ErrVerification) || errors.Is(e, ErrIdentifierConflict) {
			d, e = decide(ctx, tx, "issuer", a, reg, "conflicting", "identifier_collision", nil)
		}
		out = []domain.Decision{d}
		return e
	})
	return
}

func (s *EntityStore) EvaluateRelations(ctx context.Context, in domain.Evaluation, legacy domain.RegistryIssuer) (domain.Evaluated, error) {
	ds, err := s.Evaluate(ctx, in, legacy, true)
	if err != nil {
		return domain.Evaluated{}, fmt.Errorf("evaluate relations: %w", err)
	}
	// A repeated claim reuses the decision this call just made.
	seen := map[string]bool{}
	reused := []string{}
	for _, d := range ds {
		if d.Reused && !seen[d.ID] {
			reused = append(reused, d.ID)
		}
		seen[d.ID] = true
	}
	var out domain.Evaluated
	if err = s.db.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE id=ANY($2::uuid[])) `+currentRelations, in.Instrument, reused).Scan(&out.Total, &out.Reused); err != nil {
		return domain.Evaluated{}, fmt.Errorf("count relation decisions: %w", err)
	}
	return out, nil
}

// Decisions does not filter stale rows. Evaluate first.
func (s *EntityStore) Decisions(ctx context.Context, instrument int64, after string) ([]domain.Decision, error) {
	rows, err := s.db.Query(ctx, `SELECT `+decisionColumns+` `+currentRelations+` AND id>coalesce(nullif($2,'')::uuid,'00000000-0000-0000-0000-000000000000') ORDER BY id LIMIT 300`, instrument, after)
	if err != nil {
		return nil, fmt.Errorf("query relation decisions: %w", err)
	}
	ds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (d domain.Decision, err error) {
		err = row.Scan(&d.ID, &d.Fingerprint, &d.Edge, &d.Human, &d.Outcome, &d.Reason)
		return d, err
	})
	if err != nil {
		return nil, fmt.Errorf("read relation decisions: %w", err)
	}
	return ds, nil
}

type claim struct {
	assessment
	state, group, fact string
}

func assessRelations(ctx context.Context, tx pgx.Tx, in domain.Evaluation, v Binding, reg *string) ([]domain.Decision, error) {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM current_issuers WHERE instrument=$1 AND company=$2 AND isin=$3)`, in.Instrument, in.Company, v.ISIN).Scan(&ok); err != nil {
		return nil, err
	}
	if !ok || v.Company != in.Company {
		return nil, ErrVerification
	}
	rows, err := tx.Query(ctx, `SELECT h.raw_id,h.revision,h.digest,h.url,to_char(h.published_at AT TIME ZONE 'UTC','YYYY-MM-DD'),h.body,x
 FROM research_documents h JOIN raw_posts p ON p.id=h.raw_id AND p.revision=h.revision
 JOIN discovery_search_queries q ON q.id=h.query_id CROSS JOIN LATERAL jsonb_array_elements(h.evidence->'relations') x
 WHERE q.instrument_id=$1 AND q.normalized_entity=$2 AND h.published_at<=now()
 AND (NOT EXISTS(SELECT FROM sources s WHERE s.domain_id=h.domain_id) OR EXISTS(SELECT FROM sources s WHERE s.domain_id=h.domain_id AND s.enabled AND s.deleted_at IS NULL))
 ORDER BY h.raw_id,x::text FOR SHARE OF h,p`, in.Instrument, in.Company)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claims []claim
	groups := map[string][]string{}
	deny := map[string]bool{}
	positive := map[string]bool{}
	exclusive := map[string]string{}
	disputed := map[string]bool{}
	peers := map[string][]string{}
	for rows.Next() {
		c := claim{assessment: assessment{Input: in, Binding: v}}
		var body, id, digest string
		var rev int64
		r := &c.Proposal
		if err = rows.Scan(&id, &rev, &digest, &c.URL, &c.Date, &body, r); err != nil {
			return nil, err
		}
		r.RawID = id
		r.Revision = rev
		r.Digest = digest
		r.ReviewURL = ""
		r.CounterpartyKey = ""
		other, issuer := r.From, r.To
		if policy.IssuerName(r.From, v.Company, v.Ticker, v.Name) {
			other, issuer = r.To, r.From
		}
		trusted := false
		for _, o := range v.Origins {
			if policy.Origin(c.URL, o) {
				trusted = true
			}
		}
		matches := 0
		for _, p := range v.Parties {
			if strings.EqualFold(other, p.Name) && (p.Kind == "person") == (r.Type == "employed_by") {
				matches++
				c.Candidates = append(c.Candidates, p.Key)
				r.CounterpartyKey = p.Key
			}
		}
		c.state = policy.Role(r.Type, issuer, other, r.Quote, body)
		if idx := strings.Index(body, r.Quote); idx >= 0 {
			c.Context = body[max(0, idx-150):min(len(body), idx+len(r.Quote)+150)]
		}
		if digest != fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(body)))) {
			c.state = "rejected"
		}
		if c.state != "rejected" {
			switch {
			case !trusted || !policy.Reference(c.URL) || matches == 0:
				c.state = "insufficient"
			case matches > 1:
				c.state = "ambiguous"
				r.CounterpartyKey = ""
			case !policy.IssuerName(issuer, v.Company, v.Ticker, v.Name):
				c.state = "rejected"
			default:
				if _, _, _, e := reviewedEndpoints(*r, v.Company, v.Ticker, v.Name); e != nil && c.state != "denied" {
					c.state = "rejected"
				}
			}
		}
		c.fact = domain.CaseHash([]string{id, r.Type, other, r.Quote})
		c.group = domain.CaseHash([]string{r.Type, c.Date, strings.ToLower(other)})
		if r.Type == "employed_by" {
			c.group = r.Type + c.Date
		}
		if c.state == "denied" {
			deny[c.group] = true
		}
		if c.state == "verified" {
			positive[c.group] = true
			if r.Type == "employed_by" {
				if k := exclusive[c.group]; k != "" && k != r.CounterpartyKey {
					disputed[c.group] = true
				}
				exclusive[c.group] = r.CounterpartyKey
			}
		}
		if c.state == "denied" || c.state == "verified" {
			peers[c.group] = append(peers[c.group], c.URL+" "+r.Quote)
		}
		groups[c.group] = append(groups[c.group], domain.CaseHash(c.assessment))
		claims = append(claims, c)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	result := []domain.Decision{}
	facts := []string{}
	for _, c := range claims {
		facts = append(facts, c.fact)
		if (deny[c.group] && positive[c.group] || disputed[c.group]) && c.state == "verified" {
			c.Conflicts = peers[c.group]
			c.state = "conflicting"
		} else if c.state == "denied" {
			c.state = "rejected"
		}
		var d domain.Decision
		e := pgx.BeginFunc(ctx, tx, func(t pgx.Tx) error {
			var err error
			d, err = decide(ctx, t, c.fact, c.assessment, reg, c.state, "role_"+c.state, groups[c.group])
			if err != nil || d.Outcome != "verified" || d.Edge != "" {
				return err
			}
			return linkDecision(ctx, t, c.assessment, &d)
		})
		if errors.Is(e, ErrVerification) || errors.Is(e, ErrIdentifierConflict) {
			d, e = decide(ctx, tx, c.fact, c.assessment, reg, "ambiguous", "endpoint_collision", groups[c.group])
		}
		if e != nil {
			return nil, e
		}
		result = append(result, d)
	}
	// Obsolete reviews cannot authorize a revised or withdrawn proposal.
	if _, e := tx.Exec(ctx, "UPDATE research_decisions SET superseded_at=now() WHERE instrument=$1 AND fact<>'issuer' AND superseded_at IS NULL AND NOT(fact=ANY($2::text[]))", in.Instrument, facts); e != nil {
		return nil, e
	}
	return result, nil
}
func linkDecision(ctx context.Context, tx pgx.Tx, a assessment, d *domain.Decision) error {
	if err := promote(ctx, tx, a.Proposal, &d.ID, &d.Edge); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE research_decisions SET edge_id=$2 WHERE id=$1", d.ID, d.Edge)
	return err
}

func (s *EntityStore) Reviews(ctx context.Context, id string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := s.db.QueryRow(ctx, `SELECT coalesce(jsonb_agg(to_jsonb(x)),'[]') FROM (SELECT id,instrument,fingerprint AS version,outcome,reason,recorded_at,CASE WHEN $1::text<>'' THEN evidence END AS evidence FROM research_reviews WHERE $1='' OR id::text=$1 ORDER BY recorded_at,id LIMIT 100)x`, id).Scan(&raw)
	return raw, err
}

func (s *EntityStore) Resolve(ctx context.Context, r domain.Resolution, sessionHash []byte, reviewers []string) error {
	if (r.Action != "accept" && r.Action != "reject") || strings.TrimSpace(r.Reason) == "" || len(r.Reason) > 1000 {
		return ErrVerification
	}
	return pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.Serializable}, func(tx pgx.Tx) error {
		var actor, fact string
		var a assessment
		var reg *string
		if e := tx.QueryRow(ctx, "SELECT user_id::text FROM sessions WHERE token_hash=$1 AND expires_at>now()", sessionHash).Scan(&actor); e != nil {
			return ErrVerification
		}
		if !slices.Contains(reviewers, actor) {
			return ErrVerification
		}
		if e := tx.QueryRow(ctx, `SELECT fact,evidence,registry FROM research_reviews WHERE id=$1 AND fingerprint=$2 AND (registry IS NULL OR registry IN (SELECT digest FROM research_registry WHERE active AND expires_at>now())) FOR UPDATE`, r.ID, r.Version).Scan(&fact, &a, &reg); e != nil {
			return ErrVerification
		}
		if fact != "issuer" {
			decisions, err := assessRelations(ctx, tx, a.Input, a.Binding, reg)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(decisions, func(d domain.Decision) bool { return d.ID == r.ID && d.Fingerprint == r.Version }) {
				return ErrVerification
			}
			var current bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM research_reviews d JOIN raw_posts p ON p.id=$2 AND p.revision=$3 WHERE d.id=$1)`, r.ID, a.Proposal.RawID, a.Proposal.Revision).Scan(&current); e != nil || !current {
				return ErrVerification
			}
		}
		if _, e := tx.Exec(ctx, `UPDATE research_decisions SET reviewer=$2,resolution=$3,explanation=$4,candidate=$5,resolved_at=now() WHERE id=$1`, r.ID, actor, r.Action, r.Reason, r.Candidate); e != nil {
			return e
		}
		if r.Action == "reject" {
			return nil
		}
		if fact == "issuer" {
			if a.Input.Company != a.Binding.Company || a.Input.ExpectedTicker != "" && a.Input.ExpectedTicker != a.Binding.Ticker || a.Input.ExpectedISIN != "" && a.Input.ExpectedISIN != a.Binding.ISIN {
				return ErrVerification
			}
			if len(a.Input.Alternatives) > 1 {
				for _, candidate := range a.Input.Alternatives {
					if domain.CaseHash(candidate) == r.Candidate {
						a.Input.DirectoryIdentity = candidate
						break
					}
				}
			}
			if a.Input.Source == "" || a.Input.Instrument != a.Binding.Instrument {
				return ErrVerification
			}
			return verifyIssuer(ctx, tx, a.Binding.RegistryIssuer, a.Input.DirectoryIdentity, &r.ID)
		}
		if r.Candidate != "" {
			if !slices.Contains(a.Candidates, r.Candidate) {
				return ErrVerification
			}
			a.Proposal.CounterpartyKey = r.Candidate
		}
		if a.Proposal.CounterpartyKey == "" || policy.Role(a.Proposal.Type, a.Proposal.To, a.Proposal.From, a.Proposal.Quote, a.Proposal.Quote) == "denied" {
			return ErrVerification
		}
		return linkDecision(ctx, tx, a, &domain.Decision{ID: r.ID})
	})
}
