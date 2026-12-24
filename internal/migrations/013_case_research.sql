-- Private research only. No public-feed triggers or archived article bodies.
CREATE TABLE case_runs (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), idem text UNIQUE NOT NULL, fingerprint text NOT NULL,
 company uuid NOT NULL, request jsonb NOT NULL, policy text NOT NULL,
 status text NOT NULL DEFAULT 'queued' CHECK(status IN ('queued','collecting','searching','waiting','finished','cancelled','failed')),
 reason text NOT NULL DEFAULT '', created_at timestamptz NOT NULL, deadline timestamptz NOT NULL,
 due timestamptz NOT NULL, generation bigint NOT NULL DEFAULT 0, lease timestamptz,
 retries int NOT NULL DEFAULT 0, round int NOT NULL DEFAULT 0, stalled int NOT NULL DEFAULT 0,
 known_at timestamptz, wait_until timestamptz, pending int NOT NULL DEFAULT 0
);
CREATE INDEX case_due ON case_runs(due,id) WHERE status IN ('queued','collecting','searching','waiting');
CREATE TABLE case_rounds (
 run_id uuid REFERENCES case_runs ON DELETE CASCADE, round int NOT NULL,
 known_at timestamptz NOT NULL, valid_at date NOT NULL, manifest text NOT NULL, progress text NOT NULL, origins text NOT NULL,
 limits jsonb NOT NULL, PRIMARY KEY(run_id,round)
);
CREATE TABLE case_questions (
 run_id uuid, round int, key text, ordinal int NOT NULL, data jsonb NOT NULL,
 PRIMARY KEY(run_id,round,key), UNIQUE(run_id,round,ordinal),
 FOREIGN KEY(run_id,round) REFERENCES case_rounds ON DELETE CASCADE
);
CREATE TABLE case_evidence (
 run_id uuid, round int, id text, ordinal int NOT NULL, data jsonb NOT NULL,
 PRIMARY KEY(run_id,round,id), UNIQUE(run_id,round,ordinal),
 FOREIGN KEY(run_id,round) REFERENCES case_rounds ON DELETE CASCADE,
 CHECK (NOT data ? 'quote')
);
CREATE TABLE case_question_evidence (
 run_id uuid, round int, question text, evidence text,
 PRIMARY KEY(run_id,round,question,evidence),
 FOREIGN KEY(run_id,round,question) REFERENCES case_questions ON DELETE CASCADE,
 FOREIGN KEY(run_id,round,evidence) REFERENCES case_evidence ON DELETE CASCADE
);
CREATE TABLE case_paths (
 run_id uuid, round int, ordinal int, data jsonb NOT NULL, PRIMARY KEY(run_id,round,ordinal),
 FOREIGN KEY(run_id,round) REFERENCES case_rounds ON DELETE CASCADE
);
CREATE TABLE case_queries (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), fingerprint text NOT NULL, created_at timestamptz NOT NULL,
 status text NOT NULL DEFAULT 'reserved', results jsonb, filters jsonb NOT NULL DEFAULT '{}'
);
CREATE INDEX case_cache ON case_queries(fingerprint,created_at DESC);
CREATE TABLE case_run_queries (
 run_id uuid REFERENCES case_runs, query_id uuid REFERENCES case_queries,
 round int NOT NULL, task text NOT NULL, PRIMARY KEY(run_id,query_id), UNIQUE(run_id,task)
);
CREATE TABLE case_attempts (
 query_id uuid REFERENCES case_queries, run_id uuid REFERENCES case_runs,
 kind text NOT NULL CHECK(kind IN ('brave','jev')), slot int NOT NULL,
 reserved_at timestamptz NOT NULL, PRIMARY KEY(query_id,kind,slot)
);
CREATE INDEX case_recent ON case_attempts(reserved_at) WHERE kind='brave';
CREATE INDEX case_spend ON case_attempts(run_id);
CREATE TABLE case_urls (
 query_id uuid REFERENCES case_queries, url text, PRIMARY KEY(query_id,url)
);
CREATE TABLE case_origins (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(), subject uuid NOT NULL, scope text NOT NULL CHECK(scope IN ('post','source')),
 publisher text NOT NULL, independence_group text NOT NULL, provenance text NOT NULL,
 recorded_at timestamptz NOT NULL, retired_at timestamptz, CHECK(retired_at >= recorded_at)
);
CREATE UNIQUE INDEX case_open_origin ON case_origins(scope,subject) WHERE retired_at IS NULL;
CREATE INDEX case_origin_history ON case_origins(subject,recorded_at);

CREATE TABLE case_post_versions (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 post_id uuid NOT NULL, revision bigint NOT NULL, digest text NOT NULL, title_digest text NOT NULL,
 source_id uuid, trusted boolean NOT NULL, published_at timestamptz NOT NULL,
 companies uuid[] NOT NULL, visible boolean NOT NULL, lang text NOT NULL, url_hash text NOT NULL,
 recorded_at timestamptz NOT NULL, retired_at timestamptz, CHECK(retired_at >= recorded_at)
);
CREATE UNIQUE INDEX case_open_post ON case_post_versions(post_id) WHERE retired_at IS NULL;
CREATE INDEX case_by_time ON case_post_versions(post_id,recorded_at);
CREATE INDEX case_by_company ON case_post_versions USING gin(companies);
CREATE INDEX case_text ON posts USING gin(to_tsvector('simple',title || ' ' || content));

CREATE VIEW case_post_state AS
 SELECT p.id AS post_id,p.raw_revision AS revision,encode(sha256(convert_to(p.content,'UTF8')),'hex') AS digest,
 md5(p.title) AS title_digest,p.source_id,coalesce(s.enabled AND s.status='active',false) AS trusted,
 least(p.posted_at,p.fetched_at) AS published_at,
 ARRAY(SELECT e.id FROM post_entities pe JOIN entities e ON e.key=pe.entity
       WHERE pe.post_id=p.id AND e.kind='company' AND e.enabled ORDER BY e.id) AS companies,
 EXISTS (SELECT FROM public_posts pp WHERE pp.id=p.id) AS visible,p.lang,md5(p.url) AS url_hash
 FROM posts p LEFT JOIN sources s ON s.id=p.source_id;
INSERT INTO case_post_versions(post_id,revision,digest,title_digest,source_id,trusted,published_at,companies,visible,lang,url_hash,recorded_at)
 SELECT v.*,statement_timestamp() FROM case_post_state v;

-- Deferred checks see the final links even on merge, review and disabled extraction.
CREATE FUNCTION case_capture(pid uuid) RETURNS void LANGUAGE plpgsql AS $$
DECLARE v case_post_state; t timestamptz;
BEGIN
 SELECT * INTO v FROM case_post_state WHERE post_id=pid;
 IF NOT FOUND THEN
   UPDATE case_post_versions SET retired_at=clock_timestamp() WHERE post_id=pid AND retired_at IS NULL;
   RETURN;
 END IF;
 IF EXISTS(SELECT FROM case_post_versions h WHERE h.post_id=pid AND h.retired_at IS NULL AND
    ROW(h.revision,h.digest,h.title_digest,h.source_id,h.trusted,h.published_at,h.companies,h.visible,h.lang,h.url_hash)
    IS NOT DISTINCT FROM ROW(v.revision,v.digest,v.title_digest,v.source_id,v.trusted,v.published_at,v.companies,v.visible,v.lang,v.url_hash)) THEN RETURN; END IF;
 t:=clock_timestamp();
 UPDATE case_post_versions SET retired_at=t WHERE post_id=pid AND retired_at IS NULL;
 INSERT INTO case_post_versions(post_id,revision,digest,title_digest,source_id,trusted,published_at,companies,visible,lang,url_hash,recorded_at)
 VALUES(v.post_id,v.revision,v.digest,v.title_digest,v.source_id,v.trusted,v.published_at,v.companies,v.visible,v.lang,v.url_hash,t);
END $$;
CREATE FUNCTION case_capture_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME='posts' THEN
   PERFORM case_capture(coalesce(NEW.id,OLD.id));
 ELSIF TG_TABLE_NAME='post_entities' THEN
   PERFORM case_capture(coalesce(NEW.post_id,OLD.post_id));
   IF TG_OP='UPDATE' AND NEW.post_id<>OLD.post_id THEN PERFORM case_capture(OLD.post_id); END IF;
 ELSIF TG_TABLE_NAME='sources' THEN
   PERFORM case_capture(id) FROM posts WHERE source_id=NEW.id ORDER BY id;
 ELSE
   PERFORM case_capture(post_id) FROM post_entities WHERE entity=NEW.key ORDER BY post_id;
 END IF;
 RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER case_posts AFTER INSERT OR UPDATE OR DELETE ON posts
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION case_capture_change();
CREATE CONSTRAINT TRIGGER case_links AFTER INSERT OR UPDATE OR DELETE ON post_entities
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION case_capture_change();
CREATE CONSTRAINT TRIGGER case_trust AFTER UPDATE ON sources
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.enabled<>NEW.enabled OR OLD.status<>NEW.status)
 EXECUTE FUNCTION case_capture_change();
CREATE CONSTRAINT TRIGGER case_identity AFTER UPDATE ON entities
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.kind<>NEW.kind OR OLD.enabled<>NEW.enabled)
 EXECUTE FUNCTION case_capture_change();
