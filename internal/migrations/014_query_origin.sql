-- Only explicitly approved research queries can run without a parent post.
ALTER TABLE discovery_search_queries
    ADD COLUMN research_key text UNIQUE,
    ADD COLUMN instrument_id bigint,
    ADD COLUMN research_lang text,
    ADD COLUMN research_attempts integer NOT NULL DEFAULT 0,
    ADD CONSTRAINT research_origin CHECK (
        (research_key IS NULL AND instrument_id IS NULL AND research_lang IS NULL)
        OR (research_key IS NOT NULL AND action='depth' AND instrument_id IS NOT NULL
            AND instrument_id > 0 AND research_lang IS NOT NULL AND research_lang IN ('sv','en'))
    );

ALTER TABLE discovery_posts ALTER COLUMN from_post_id DROP NOT NULL,
    ADD CONSTRAINT discovery_origin CHECK (from_post_id IS NOT NULL OR discovery_search_query_id IS NOT NULL);
