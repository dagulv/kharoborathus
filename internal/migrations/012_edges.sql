CREATE TABLE entity_identifiers (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  entity TEXT NOT NULL REFERENCES entities(key),
  scheme TEXT NOT NULL,
  namespace TEXT NOT NULL DEFAULT '',
  value TEXT NOT NULL,
  source TEXT NOT NULL,
  valid_from DATE,
  valid_to DATE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (valid_to IS NULL OR valid_from IS NULL OR valid_from < valid_to)
);
CREATE INDEX identifier_lookup_idx ON entity_identifiers (scheme, namespace, value);
CREATE INDEX identifier_owner_idx ON entity_identifiers (entity);

CREATE TABLE edges (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  from_entity TEXT NOT NULL REFERENCES entities(key),
  type TEXT NOT NULL,
  to_entity TEXT NOT NULL REFERENCES entities(key),
  relation_key TEXT NOT NULL,
  valid_from DATE,
  valid_to DATE,
  props JSONB NOT NULL DEFAULT '{}',
  support JSONB NOT NULL DEFAULT '{}',
  disputed BOOLEAN NOT NULL DEFAULT false,
  observed_at TIMESTAMPTZ NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (from_entity <> to_entity),
  CHECK (valid_to IS NULL OR valid_from IS NULL OR valid_from <= valid_to),
  UNIQUE (from_entity, type, to_entity, relation_key)
);
CREATE INDEX edges_to_idx ON edges (to_entity, type);

CREATE TABLE edge_assertions (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  edge_id UUID,
  from_id UUID NOT NULL,
  to_id UUID NOT NULL,
  type TEXT NOT NULL,
  qualifier TEXT,
  post_id UUID NOT NULL REFERENCES posts(id),
  post_revision BIGINT NOT NULL,
  body_digest TEXT NOT NULL,
  source_id UUID NOT NULL,
  trusted BOOLEAN NOT NULL,
  quote TEXT NOT NULL CHECK (char_length(quote) BETWEEN 1 AND 400),
  statement TEXT NOT NULL CHECK (statement IN ('assert','change','end','deny')),
  props JSONB NOT NULL DEFAULT '{}',
  valid_from DATE,
  valid_to DATE,
  published_at TIMESTAMPTZ NOT NULL,
  recorded_at TIMESTAMPTZ NOT NULL,
  superseded_at TIMESTAMPTZ,
  reason TEXT,
  CHECK (from_id <> to_id),
  CHECK (valid_to IS NULL OR valid_from IS NULL OR valid_from <= valid_to),
  CHECK (superseded_at IS NULL OR superseded_at >= recorded_at)
);
CREATE INDEX assertions_post_idx ON edge_assertions (post_id, post_revision);
CREATE INDEX assertions_edge_idx ON edge_assertions (edge_id, superseded_at);
CREATE INDEX assertions_family_idx ON edge_assertions (from_id, type, to_id, published_at);
