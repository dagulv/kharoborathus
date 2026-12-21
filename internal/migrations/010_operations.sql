CREATE TABLE ingestion_control (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    paused boolean NOT NULL DEFAULT true
);
INSERT INTO ingestion_control DEFAULT VALUES;

-- Hard limits on outbound attempts. Dollar budgets are in millionths of a dollar.
CREATE TABLE provider_limits (
    provider text PRIMARY KEY,
    daily_limit integer NOT NULL DEFAULT 0 CHECK (daily_limit >= 0),
    budget_micros integer NOT NULL CHECK (budget_micros >= 0)
);
INSERT INTO provider_limits (provider,daily_limit,budget_micros)
VALUES ('jev',2000,1000000), ('deepseek',400,4000000), ('brave',0,0);
CREATE TABLE provider_usage (
    provider text REFERENCES provider_limits,
    day date NOT NULL,
    attempts integer NOT NULL,
    estimated_micros bigint NOT NULL,
    PRIMARY KEY (provider, day)
);
CREATE TABLE database_samples (
    sampled_at timestamptz PRIMARY KEY,
    bytes bigint NOT NULL
);
CREATE TABLE backfill_jobs (
    source_id uuid PRIMARY KEY REFERENCES sources ON DELETE CASCADE,
    page integer NOT NULL DEFAULT 1,
    next_url text NOT NULL DEFAULT '',
    ready_at timestamptz NOT NULL DEFAULT now(),
    last_error text
);
CREATE INDEX raw_revision_time ON raw_posts(revision_at);
CREATE INDEX raw_queue_age ON raw_posts(status, revision_at) WHERE status IN ('pending','extracted','accepted');
CREATE INDEX raw_received ON raw_posts(created_at);
CREATE INDEX fetch_activity ON logs(created_at) WHERE type='step' AND metadata->>'step'='fetch' AND metadata->>'outcome'='passed';
