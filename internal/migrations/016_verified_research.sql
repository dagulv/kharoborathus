-- Registry attestations bind a market instrument to an existing Core identity.
CREATE TABLE verified_issuers (
 instrument bigint PRIMARY KEY CHECK(instrument>0),
 company text NOT NULL REFERENCES entities(key),
 isin text UNIQUE NOT NULL, orgnr text NOT NULL, ticker text NOT NULL,
 registry_url text NOT NULL, directory_source text NOT NULL,
 verified_at timestamptz NOT NULL DEFAULT now()
);

CREATE VIEW current_issuers AS
 SELECT v.* FROM verified_issuers v JOIN entities e ON e.key=v.company
 WHERE e.enabled AND e.kind='company' AND e.status='active'
 AND EXISTS(SELECT FROM entity_identifiers i WHERE i.entity=v.company AND i.scheme='isin'
   AND i.value=v.isin AND daterange(i.valid_from,i.valid_to) @> current_date)
 AND EXISTS(SELECT FROM entity_identifiers i WHERE i.entity=v.company AND i.scheme='orgnr'
   AND i.namespace='SE' AND i.value=v.orgnr AND daterange(i.valid_from,i.valid_to) @> current_date);

-- Documents stay out of posts. Only the exact reviewed claim is released.
CREATE TABLE research_promotions (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 edge_id uuid NOT NULL REFERENCES edges(id),
 raw_id uuid NOT NULL, revision bigint NOT NULL, digest text NOT NULL,
 quote text NOT NULL CHECK(char_length(quote) BETWEEN 1 AND 400),
 review_url text NOT NULL, recorded_at timestamptz NOT NULL DEFAULT now(),
 FOREIGN KEY(raw_id,revision) REFERENCES research_documents(raw_id,revision),
 UNIQUE(edge_id,raw_id,revision)
);
CREATE INDEX research_promotion_doc ON research_promotions(raw_id,revision);

CREATE VIEW verified_research AS
 SELECT a.id,a.edge_id,f.id AS from_id,t.id AS to_id,g.type,a.raw_id,a.revision,a.digest,
 h.domain_id,h.url,q.research_lang AS lang,h.published_at,a.recorded_at,a.quote,a.review_url
 FROM research_promotions a JOIN edges g ON g.id=a.edge_id
 JOIN entities f ON f.key=g.from_entity JOIN entities t ON t.key=g.to_entity
 JOIN research_documents h ON h.raw_id=a.raw_id AND h.revision=a.revision AND h.digest=a.digest
 JOIN raw_posts r ON r.id=h.raw_id AND r.revision=h.revision
 JOIN discovery_search_queries q ON q.id=h.query_id
 JOIN current_issuers v ON v.instrument=q.instrument_id AND v.company=q.normalized_entity
 WHERE f.enabled AND t.enabled AND position(a.quote in h.body)>0
 AND (NOT EXISTS (SELECT FROM sources s WHERE s.domain_id=h.domain_id)
   OR EXISTS (SELECT FROM sources s WHERE s.domain_id=h.domain_id AND s.enabled AND s.deleted_at IS NULL));

CREATE VIEW graph_evidence AS
 SELECT id,edge_id,post_id,post_revision,quote,published_at,statement,props,valid_from,valid_to,trusted,
 NULL::uuid AS raw_id,NULL::text AS url,NULL::text AS review_url FROM live_assertions
 UNION ALL
 SELECT id,edge_id,NULL,revision,quote,published_at,'assert','{}',NULL,NULL,true,raw_id,url,review_url
 FROM verified_research;

CREATE OR REPLACE VIEW supported_edges AS
 SELECT g.* FROM edges g WHERE EXISTS
 (SELECT 1 FROM graph_evidence a WHERE a.edge_id=g.id AND a.trusted);
