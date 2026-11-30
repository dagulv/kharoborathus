ALTER TABLE entities ADD COLUMN id UUID NOT NULL DEFAULT gen_random_uuid();
CREATE UNIQUE INDEX entities_id_idx ON entities (id);

-- Set once, when the content first arrives. A resync never moves it.
ALTER TABLE raw_posts ADD COLUMN fetched_at TIMESTAMPTZ;
-- The default keeps the running api's inserts working until the new code ships.
ALTER TABLE posts ADD COLUMN fetched_at TIMESTAMPTZ NOT NULL DEFAULT now();

UPDATE raw_posts SET fetched_at = created_at WHERE content IS NOT NULL;

-- LEAST skips the NULL of a post without a raw post.
UPDATE posts p SET fetched_at = LEAST(p.created_at, (SELECT r.created_at FROM raw_posts r WHERE r.url = p.url));

CREATE TABLE change_clock (pos BIGINT NOT NULL);
INSERT INTO change_clock VALUES (0);

CREATE TABLE changes (
  rec BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY, -- order within a transaction
  pos BIGINT UNIQUE, -- set at commit
  xid xid8 NOT NULL DEFAULT pg_current_xact_id(),
  kind TEXT NOT NULL, -- post | entity | post_entity | source | tag
  op TEXT NOT NULL, -- created | updated | removed
  ref TEXT NOT NULL, -- post, entity or source id, tag key, or post id and entity id joined by a colon
  data JSONB, -- set at record for removed, at commit otherwise
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX changes_pending_idx ON changes (xid) WHERE pos IS NULL;
CREATE INDEX changes_ref_idx ON changes (kind, ref, pos DESC);

CREATE FUNCTION source_trust(source_id UUID) RETURNS JSONB LANGUAGE sql STABLE AS $$
  SELECT jsonb_build_object(
    'trusted', s.enabled AND s.status = 'active',
    'status', s.status,
    'origin', CASE WHEN EXISTS (SELECT 1 FROM source_discovered_by_post sd WHERE sd.source_id = s.id) THEN 'discovered' ELSE 'manual' END
  )
  FROM sources s
  WHERE s.id = source_id
$$;

-- Each snapshot sets its own zone, so timestamps render the same in every session.
CREATE FUNCTION post_change(id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
  SELECT jsonb_build_object(
    'id', p.id,
    'url', p.url,
    'lang', p.lang,
    'sourceId', p.source_id,
    'domainId', p.domain_id,
    'domainUrl', d.base_url,
    'title', p.title,
    'shortContent', p.short_content,
    'tags', to_jsonb(p.tags),
    'authors', to_jsonb(p.authors),
    'postedAt', p.posted_at,
    'fetchedAt', p.fetched_at,
    'createdAt', p.created_at,
    'updatedAt', p.updated_at,
    'source', source_trust(p.source_id)
  )
  FROM posts p
  JOIN domains d ON d.id = p.domain_id
  WHERE p.id = post_change.id
$$;

CREATE FUNCTION entity_change(id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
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
  WHERE e.id = entity_change.id
$$;

CREATE FUNCTION post_entity_change(post_id UUID, entity_id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
  SELECT jsonb_build_object(
    'postId', pe.post_id,
    'entityId', e.id,
    'entityKey', e.key,
    'createdAt', pe.created_at
  )
  FROM post_entities pe
  JOIN entities e ON e.key = pe.entity
  WHERE pe.post_id = post_entity_change.post_id AND e.id = post_entity_change.entity_id
$$;

CREATE FUNCTION source_change(id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
  SELECT jsonb_build_object(
    'id', s.id,
    'url', s.url,
    'domainId', s.domain_id,
    'domainUrl', d.base_url,
    'enabled', s.enabled,
    'createdAt', s.created_at
  ) || source_trust(s.id)
  FROM sources s
  JOIN domains d ON d.id = s.domain_id
  WHERE s.id = source_change.id
$$;

CREATE FUNCTION tag_change(key TEXT) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
  SELECT jsonb_build_object(
    'key', t.key,
    'status', t.status,
    'enabled', t.enabled,
    'aliases', COALESCE((SELECT jsonb_agg(a.alias ORDER BY a.alias) FROM tag_aliases a WHERE a.key = t.key), '[]'::jsonb),
    'createdAt', t.created_at
  )
  FROM tags t
  WHERE t.key = tag_change.key
$$;

CREATE FUNCTION change_data(kind TEXT, ref TEXT) RETURNS JSONB LANGUAGE sql STABLE AS $$
  SELECT CASE kind
    WHEN 'post' THEN post_change(ref::uuid)
    WHEN 'entity' THEN entity_change(ref::uuid)
    WHEN 'post_entity' THEN post_entity_change(split_part(ref, ':', 1)::uuid, split_part(ref, ':', 2)::uuid)
    WHEN 'source' THEN source_change(ref::uuid)
    WHEN 'tag' THEN tag_change(ref)
  END
$$;

-- Fires per row at commit. The first call flushes every pending row of the transaction, later calls find none.
CREATE FUNCTION flush_changes() RETURNS trigger LANGUAGE plpgsql AS $$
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

CREATE CONSTRAINT TRIGGER changes_flush
AFTER INSERT ON changes
DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW EXECUTE FUNCTION flush_changes();
