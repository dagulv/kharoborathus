ALTER TABLE post_entities ADD COLUMN relevance SMALLINT;
ALTER TABLE post_entities ADD COLUMN sentiment REAL;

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
  WHERE pe.post_id = post_entity_change.post_id AND e.id = post_entity_change.entity_id
$$;
