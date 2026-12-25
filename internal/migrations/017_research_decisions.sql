CREATE TABLE research_registry (
 digest text PRIMARY KEY, snapshot jsonb NOT NULL, expires_at timestamptz NOT NULL,
 imported_at timestamptz NOT NULL DEFAULT now(), active boolean NOT NULL DEFAULT true
);
CREATE UNIQUE INDEX one_registry ON research_registry(active) WHERE active;
CREATE TABLE research_decisions (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), instrument bigint NOT NULL, fact text NOT NULL,
 fingerprint text NOT NULL, policy text NOT NULL, outcome text NOT NULL, reason text NOT NULL,
 evidence jsonb NOT NULL, registry text REFERENCES research_registry(digest),
 recorded_at timestamptz NOT NULL DEFAULT now(), superseded_at timestamptz,
 previous uuid REFERENCES research_decisions, edge_id uuid REFERENCES edges,
 reviewer text, candidate text, resolution text, explanation text, resolved_at timestamptz,
 CHECK (resolution IS NULL OR outcome IN ('ambiguous','conflicting'))
);
CREATE UNIQUE INDEX current_decision ON research_decisions(instrument,fact) WHERE superseded_at IS NULL;
CREATE VIEW research_reviews AS SELECT * FROM research_decisions WHERE superseded_at IS NULL
 AND outcome IN ('ambiguous','conflicting') AND resolution IS NULL;
ALTER TABLE verified_issuers ADD COLUMN decision_id uuid REFERENCES research_decisions;
ALTER TABLE research_promotions ADD COLUMN decision_id uuid REFERENCES research_decisions;
ALTER TABLE research_promotions ALTER COLUMN review_url DROP NOT NULL;
ALTER TABLE research_promotions ADD CHECK(review_url IS NOT NULL OR decision_id IS NOT NULL);
CREATE VIEW eligible_decisions AS SELECT d.id FROM research_decisions d
 LEFT JOIN research_registry r ON r.digest=d.registry
 WHERE d.superseded_at IS NULL AND (d.registry IS NULL OR (r.active AND r.expires_at>now()))
 AND (d.outcome='verified' OR d.resolution='accept');
CREATE OR REPLACE VIEW current_issuers AS
 SELECT v.instrument,v.company,v.isin,v.orgnr,v.ticker,v.registry_url,v.directory_source,v.verified_at FROM verified_issuers v JOIN entities e ON e.key=v.company
 WHERE (v.decision_id IS NULL OR v.decision_id IN (SELECT id FROM eligible_decisions))
 AND NOT EXISTS(SELECT FROM research_reviews x WHERE x.instrument=v.instrument AND x.fact='issuer')
 AND e.enabled AND e.kind='company' AND e.status='active'
 AND EXISTS(SELECT FROM entity_identifiers i WHERE i.entity=v.company AND i.scheme='isin'
   AND i.value=v.isin AND daterange(i.valid_from,i.valid_to) @> current_date)
 AND EXISTS(SELECT FROM entity_identifiers i WHERE i.entity=v.company AND i.scheme='orgnr'
   AND i.namespace='SE' AND i.value=v.orgnr AND daterange(i.valid_from,i.valid_to) @> current_date);

-- Documents stay out of posts. Only the exact reviewed claim is released.
CREATE OR REPLACE VIEW verified_research AS
 SELECT a.id,a.edge_id,f.id AS from_id,t.id AS to_id,g.type,a.raw_id,a.revision,a.digest,
 h.domain_id,h.url,q.research_lang AS lang,h.published_at,a.recorded_at,a.quote,a.review_url
 FROM research_promotions a JOIN edges g ON g.id=a.edge_id
 JOIN entities f ON f.key=g.from_entity JOIN entities t ON t.key=g.to_entity
 JOIN research_documents h ON h.raw_id=a.raw_id AND h.revision=a.revision AND h.digest=a.digest
 JOIN raw_posts r ON r.id=h.raw_id AND r.revision=h.revision
 JOIN discovery_search_queries q ON q.id=h.query_id
 JOIN current_issuers v ON v.instrument=q.instrument_id AND v.company=q.normalized_entity
 WHERE (a.decision_id IS NULL OR a.decision_id IN (SELECT id FROM eligible_decisions))
 AND f.enabled AND t.enabled AND position(a.quote in h.body)>0
 AND (NOT EXISTS (SELECT FROM sources s WHERE s.domain_id=h.domain_id)
   OR EXISTS (SELECT FROM sources s WHERE s.domain_id=h.domain_id AND s.enabled AND s.deleted_at IS NULL));
