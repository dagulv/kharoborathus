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

CREATE OR REPLACE FUNCTION entity_change(id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
  SELECT jsonb_build_object(
    'id', e.id,
    'key', e.key,
    'name', e.name,
    'kind', e.kind,
    'status', e.status,
    'enabled', e.enabled,
    'tags', COALESCE((
      SELECT jsonb_agg(et.tag ORDER BY et.tag)
      FROM entity_tags et
      WHERE et.entity = e.key
    ), '[]'::jsonb),
    'aliases', COALESCE((SELECT jsonb_agg(a.alias ORDER BY a.alias) FROM entity_aliases a WHERE a.key = e.key), '[]'::jsonb),
    'createdAt', e.created_at
  )
  FROM entities e
  WHERE e.id = entity_change.id AND e.kind <> 'person'
$$;

CREATE OR REPLACE FUNCTION post_entity_change(post_id UUID, entity_id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
  SELECT jsonb_build_object(
    'postId', pe.post_id,
    'entityId', e.id,
    'entityKey', e.key,
    'relevance', pe.relevance,
    'sentiment', pe.sentiment,
    'createdAt', pe.created_at
  )
  FROM post_entities pe
  JOIN entities e ON e.key = pe.entity
  WHERE pe.post_id = post_entity_change.post_id AND e.id = post_entity_change.entity_id AND e.kind <> 'person'
$$;

CREATE OR REPLACE FUNCTION event_change(id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
  SELECT jsonb_build_object(
    'id', ev.id,
    'entityId', e.id,
    'entityKey', e.key,
    'action', ev.action,
    'startedAt', ev.started_at,
    'createdAt', ev.created_at,
    'updatedAt', ev.updated_at
  )
  FROM events ev
  JOIN entities e ON e.key = ev.entity
  WHERE ev.id = event_change.id AND e.kind <> 'person'
$$;

CREATE OR REPLACE FUNCTION event_post_change(event_id UUID, post_id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
  SELECT jsonb_build_object(
    'eventId', ep.event_id,
    'postId', ep.post_id,
    'createdAt', ep.created_at
  )
  FROM event_posts ep JOIN events ev ON ev.id = ep.event_id JOIN entities e ON e.key = ev.entity
  WHERE ep.event_id = event_post_change.event_id AND ep.post_id = event_post_change.post_id AND e.kind <> 'person'
$$;

CREATE VIEW live_assertions AS
SELECT a.* FROM edge_assertions a JOIN public_posts p ON p.id=a.post_id
WHERE a.superseded_at IS NULL AND a.edge_id IS NOT NULL;

CREATE VIEW supported_edges AS
SELECT g.* FROM edges g
WHERE EXISTS (SELECT 1 FROM live_assertions a WHERE a.edge_id=g.id AND a.trusted);

CREATE FUNCTION edge_change(ref UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
 SELECT jsonb_build_object(
   'id',g.id,'type',g.type,'fromId',f.id,'fromKey',f.key,'toId',t.id,'toKey',t.key,
   'validFrom',g.valid_from,'validTo',g.valid_to,'props',g.props,'support',g.support,
   'disputed',g.disputed,'observedAt',g.observed_at,'createdAt',g.created_at,'updatedAt',g.updated_at)
 FROM supported_edges g JOIN entities f ON f.key=g.from_entity JOIN entities t ON t.key=g.to_entity
 WHERE g.id=ref AND f.kind <> 'person' AND t.kind <> 'person'
$$;

CREATE FUNCTION assertion_change(ref UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
 SELECT jsonb_build_object(
   'assertionId',a.id,'edgeId',a.edge_id,'postId',a.post_id,'revision',a.post_revision,
   'quote',a.quote,'at',a.published_at,'statement',a.statement,'props',a.props,
   'validFrom',a.valid_from,'validTo',a.valid_to,'trusted',a.trusted,'recordedAt',a.recorded_at)
 FROM live_assertions a WHERE a.id=ref AND edge_change(a.edge_id) IS NOT NULL
$$;

CREATE OR REPLACE FUNCTION change_data(kind TEXT, ref TEXT) RETURNS JSONB LANGUAGE sql STABLE AS $$
  SELECT CASE kind
    WHEN 'post' THEN post_change(ref::uuid)
    WHEN 'entity' THEN entity_change(ref::uuid)
    WHEN 'post_entity' THEN post_entity_change(split_part(ref, ':', 1)::uuid, split_part(ref, ':', 2)::uuid)
    WHEN 'source' THEN source_change(ref::uuid)
    WHEN 'tag' THEN tag_change(ref)
    WHEN 'event' THEN event_change(ref::uuid)
    WHEN 'event_post' THEN event_post_change(split_part(ref, ':', 1)::uuid, split_part(ref, ':', 2)::uuid)
    WHEN 'duplicate' THEN duplicate_change(ref::uuid)
    WHEN 'edge' THEN edge_change(ref::uuid)
    WHEN 'edge_assertion' THEN assertion_change(ref::uuid)
  END
$$;


CREATE OR REPLACE FUNCTION flush_changes() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  n BIGINT;
  base BIGINT;
BEGIN
  -- Checking only this row keeps each later call O(1). A flushed row has its pos set.
  IF NOT EXISTS (SELECT 1 FROM changes WHERE rec = NEW.rec AND pos IS NULL) THEN
    RETURN NULL;
  END IF;

  -- A later created or updated of the same row folds into the first. Removed stays its own change.
  DELETE FROM changes WHERE rec IN (
    SELECT rec FROM (
      SELECT rec, row_number() OVER (PARTITION BY kind, ref ORDER BY rec) AS nth
      FROM changes
      WHERE xid = pg_current_xact_id() AND pos IS NULL AND op <> 'removed'
    ) d
    WHERE nth > 1
  );

  -- Suppressed snapshots never consume public cursor positions.
  DELETE FROM changes WHERE xid=pg_current_xact_id() AND pos IS NULL
    AND kind IN ('entity','post_entity','event','event_post','edge','edge_assertion')
    AND data IS NULL AND change_data(kind,ref) IS NULL;

  SELECT count(*) INTO n FROM changes WHERE xid = pg_current_xact_id() AND pos IS NULL;

  -- The clock row stays locked until commit, so positions follow commit order.
  UPDATE change_clock SET pos = pos + n RETURNING pos - n INTO base;

  UPDATE changes c
  SET pos = base + o.rn, data = COALESCE(c.data, change_data(c.kind, c.ref))
  FROM (
    SELECT rec, row_number() OVER (ORDER BY rec) AS rn
    FROM changes
    WHERE xid = pg_current_xact_id() AND pos IS NULL
  ) o
  WHERE c.rec = o.rec;

  RETURN NULL;
END
$$;
