-- Private evidence. Never a source of public posts, news events or accepted edges.
CREATE TABLE research_documents (
 raw_id uuid NOT NULL REFERENCES raw_posts ON DELETE CASCADE,
 revision bigint NOT NULL,
 query_id uuid NOT NULL REFERENCES discovery_search_queries ON DELETE CASCADE,
 domain_id uuid NOT NULL REFERENCES domains,
 url text NOT NULL,
 title text NOT NULL,
 published_at timestamptz NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT now(),
 body text NOT NULL,
 digest text NOT NULL,
 evidence jsonb NOT NULL,
 PRIMARY KEY(raw_id,revision)
);
CREATE INDEX research_documents_query ON research_documents(query_id);
