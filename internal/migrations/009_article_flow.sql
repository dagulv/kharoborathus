ALTER TABLE raw_posts
    ADD COLUMN claim_id bigint NOT NULL DEFAULT 0,
    ADD COLUMN manual_override boolean NOT NULL DEFAULT false,
    ADD COLUMN revision bigint NOT NULL DEFAULT 1,
    ADD COLUMN revision_at timestamptz,
    ADD COLUMN next_attempt_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN last_error text;

-- Only the previous version used created_at as the latest content timestamp.
UPDATE raw_posts SET revision_at = created_at;
ALTER TABLE raw_posts ALTER COLUMN revision_at SET DEFAULT now(), ALTER COLUMN revision_at SET NOT NULL;
UPDATE raw_posts r SET status = 'published', retry_count = 0
FROM posts p WHERE p.url = r.url AND p.updated_at >= r.created_at
    AND r.status IN ('accepted','failed') AND r.content IS NOT NULL;
UPDATE raw_posts SET status = 'extracted' WHERE status = 'pending' AND content IS NOT NULL;
UPDATE raw_posts SET status = 'accepted' WHERE status = 'failed' AND content IS NOT NULL AND retry_count < 10;

CREATE INDEX raw_work ON raw_posts(status, next_attempt_at, id) WHERE status IN ('pending','accepted','extracted');
CREATE INDEX raw_representative ON raw_posts(revision_at) WHERE status IN ('accepted','published');

-- The latest committed version replaces any outstanding discovery for that post.
CREATE TABLE post_discovery (
    post_id uuid PRIMARY KEY REFERENCES posts(id) ON DELETE CASCADE,
    raw_post_id uuid NOT NULL REFERENCES raw_posts(id) ON DELETE CASCADE,
    events jsonb NOT NULL,
    linked jsonb NOT NULL,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    retry_count int NOT NULL DEFAULT 0,
    last_error text
);
CREATE INDEX post_discovery_ready ON post_discovery(next_attempt_at);
CREATE INDEX raw_discovery ON raw_posts(discovery_post_id) WHERE discovery_post_id IS NOT NULL;
ALTER TABLE discovery_search_queries ADD COLUMN next_attempt_at timestamptz NOT NULL DEFAULT now();

ALTER TABLE posts ADD COLUMN raw_revision bigint NOT NULL DEFAULT 0;
UPDATE posts p SET raw_revision=r.revision FROM raw_posts r WHERE r.status='published' AND r.url=p.url;
UPDATE raw_posts r SET status = 'extracted', duplicate_of = NULL
FROM raw_posts parent WHERE r.duplicate_of = parent.id AND r.status = 'duplicate'
    AND parent.status NOT IN ('accepted', 'published') AND r.content IS NOT NULL;
CREATE INDEX discovery_ready ON discovery_posts(created_at DESC) WHERE status = 'pending';

-- Finish the originating link in the same commit as the raw fetch. A later
-- quality decision or resync must never rewrite that first fetch outcome.
UPDATE discovery_posts d SET checked_at = now(), status = CASE
    WHEN r.content IS NOT NULL THEN 'accepted'
    WHEN r.status = 'missing' THEN 'rejected' ELSE r.status END
FROM raw_posts r WHERE r.discovery_post_id = d.id AND d.status = 'pending' AND r.status <> 'pending';

CREATE FUNCTION finish_article_fetch() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE discovery_posts SET checked_at = now(), status = CASE NEW.status
        WHEN 'extracted' THEN 'accepted' WHEN 'missing' THEN 'rejected' ELSE NEW.status END
    WHERE id = NEW.discovery_post_id AND status = 'pending';
    RETURN NEW;
END $$;
CREATE TRIGGER finish_article_fetch AFTER UPDATE OF status ON raw_posts
    FOR EACH ROW WHEN (OLD.status = 'pending' AND NEW.status <> 'pending' AND NEW.discovery_post_id IS NOT NULL)
    EXECUTE FUNCTION finish_article_fetch();

-- Wait for the replacement decision before rechecking copies. If the original
-- still matches, the normal duplicate check sees it before any classifier call.
CREATE FUNCTION release_article_copies() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE raw_posts SET status = 'extracted', duplicate_of = NULL, next_attempt_at = now()
    WHERE duplicate_of = OLD.id AND status = 'duplicate';
    RETURN NEW;
END $$;
CREATE TRIGGER release_article_copies AFTER UPDATE OF status ON raw_posts
    FOR EACH ROW WHEN (OLD.status <> NEW.status AND NEW.status IN ('accepted','rejected','duplicate','failed','missing'))
    EXECUTE FUNCTION release_article_copies();
