-- Attempts to read a stored news post as private evidence. The post itself never changes.
CREATE TABLE known_releases (
 instrument_id bigint NOT NULL,
 raw_id uuid NOT NULL REFERENCES raw_posts ON DELETE CASCADE,
 revision bigint NOT NULL,
 attempts integer NOT NULL DEFAULT 0,
 next_attempt_at timestamptz NOT NULL DEFAULT now(),
 failed text,
 PRIMARY KEY(instrument_id,raw_id,revision)
);
