ALTER TABLE raw_posts ADD COLUMN urgency REAL;
ALTER TABLE raw_posts ADD COLUMN rushed_at TIMESTAMPTZ;
CREATE INDEX raw_posts_rushed_at_idx ON raw_posts (rushed_at) WHERE rushed_at IS NOT NULL;
