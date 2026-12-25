CREATE TABLE IF NOT EXISTS market_cursor (
  singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  pos bigint NOT NULL DEFAULT 0
);
INSERT INTO market_cursor DEFAULT VALUES ON CONFLICT DO NOTHING;

-- One current version per public event. New evidence invalidates old claims.
CREATE TABLE IF NOT EXISTS market_events (
  event_id uuid PRIMARY KEY,
  entity text NOT NULL,
  revision bigint NOT NULL,
  evidence jsonb NOT NULL,
  reaction jsonb,
  finding jsonb,
  attempts int NOT NULL DEFAULT 0,
  available_at timestamptz NOT NULL DEFAULT now(),
  lease uuid,
  completed_at timestamptz
);
CREATE INDEX IF NOT EXISTS market_pending ON market_events(entity,available_at)
  WHERE finding IS NULL;
CREATE TABLE IF NOT EXISTS market_runs (
  day date PRIMARY KEY,
  launches int NOT NULL
);
CREATE INDEX IF NOT EXISTS market_evidence_posts ON market_events USING gin ((evidence->'posts') jsonb_path_ops);
CREATE INDEX IF NOT EXISTS market_entity_id ON market_events ((evidence->>'entityId'));

CREATE TABLE IF NOT EXISTS research_sessions(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), request_key text UNIQUE NOT NULL, request_hash text NOT NULL,
 request jsonb NOT NULL, profile jsonb NOT NULL, profile_hash text NOT NULL, workflow text NOT NULL DEFAULT 'v1',
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
 state text NOT NULL DEFAULT 'queued', phase text NOT NULL DEFAULT 'identity', reason text NOT NULL DEFAULT '',
 progress jsonb NOT NULL DEFAULT '{}', due timestamptz NOT NULL DEFAULT now(), generation bigint NOT NULL DEFAULT 0,
 owner uuid, lease_until timestamptz, launched boolean NOT NULL DEFAULT false, manifest text
);
CREATE INDEX IF NOT EXISTS research_due ON research_sessions(due) WHERE state IN ('queued','waiting','running','cancelling');
CREATE TABLE IF NOT EXISTS research_steps(
 session_id uuid REFERENCES research_sessions, generation bigint, phase text NOT NULL, input_hash text NOT NULL,
 started timestamptz NOT NULL DEFAULT now(), completed timestamptz, PRIMARY KEY(session_id,generation)
);
CREATE TABLE IF NOT EXISTS research_events(
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, session_id uuid REFERENCES research_sessions,
 recorded timestamptz NOT NULL DEFAULT now(), state text NOT NULL, phase text NOT NULL, reason text NOT NULL
);
CREATE TABLE IF NOT EXISTS research_artifacts(
 session_id uuid REFERENCES research_sessions, id text NOT NULL, kind text NOT NULL, digest text NOT NULL,
 size int NOT NULL CHECK(size BETWEEN 0 AND 8388608), staged bytea, PRIMARY KEY(session_id,id)
);
