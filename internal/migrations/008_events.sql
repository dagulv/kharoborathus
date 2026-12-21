-- No constraint ties duplicate_of to status: the old api's resync sets a duplicate back to pending without clearing it.
ALTER TABLE raw_posts ADD COLUMN duplicate_of UUID REFERENCES raw_posts (id) ON DELETE SET NULL;
CREATE INDEX raw_posts_duplicate_of_idx ON raw_posts (duplicate_of) WHERE duplicate_of IS NOT NULL;

CREATE TABLE events (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  entity TEXT NOT NULL REFERENCES entities (key) ON DELETE CASCADE,
  action TEXT NOT NULL REFERENCES tags (key) ON DELETE CASCADE,
  started_at TIMESTAMPTZ NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX events_entity_action_idx ON events (entity, action, started_at);
CREATE INDEX events_started_idx ON events (started_at, id);

CREATE TABLE event_posts (
  event_id UUID NOT NULL REFERENCES events (id) ON DELETE CASCADE,
  post_id UUID NOT NULL REFERENCES posts (id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (event_id, post_id)
);

CREATE INDEX event_posts_post_idx ON event_posts (post_id);

ALTER TABLE discovery_search_queries ADD COLUMN event_id UUID REFERENCES events (id) ON DELETE SET NULL;
CREATE INDEX discovery_search_queries_event_idx ON discovery_search_queries (event_id) WHERE event_id IS NOT NULL;

CREATE FUNCTION event_change(id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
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
  WHERE ev.id = event_change.id
$$;

CREATE FUNCTION event_post_change(event_id UUID, post_id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
  SELECT jsonb_build_object(
    'eventId', ep.event_id,
    'postId', ep.post_id,
    'createdAt', ep.created_at
  )
  FROM event_posts ep
  WHERE ep.event_id = event_post_change.event_id AND ep.post_id = event_post_change.post_id
$$;

-- A raw post and the post it became share a url. NULL until the original is a post.
CREATE FUNCTION duplicate_change(id UUID) RETURNS JSONB LANGUAGE sql STABLE SET timezone = 'UTC' AS $$
  SELECT jsonb_build_object(
    'id', r.id,
    'postId', p.id,
    'url', r.url,
    'sourceId', r.source_id,
    'domainUrl', d.base_url,
    'fetchedAt', r.fetched_at,
    'source', source_trust(r.source_id)
  )
  FROM raw_posts r
  JOIN raw_posts o ON o.id = r.duplicate_of
  JOIN posts p ON p.url = o.url
  JOIN domains d ON d.id = r.domain_id
  WHERE r.id = duplicate_change.id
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
  END
$$;
