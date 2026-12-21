-- Aggregate only. Use with current enrichment traces and the active tag vocabulary.
WITH sample AS (
 SELECT DISTINCT ON (metadata->>'raw_post_id') metadata->>'raw_post_id' AS id,
 response#>'{content,0,input,tags}' AS tags
 FROM logs WHERE type='deepseek' AND metadata->>'step'='enrich'
 AND jsonb_typeof(response#>'{content,0,input,tags}')='array'
 ORDER BY metadata->>'raw_post_id',created_at DESC
), proposals AS (
 SELECT DISTINCT id, translate(lower(trim(t->>'key')), ' -', '__') AS key
 FROM sample CROSS JOIN LATERAL jsonb_array_elements(tags) WITH ORDINALITY AS a(t,n)
 WHERE n<=5
), scores AS (
 SELECT DISTINCT s.id,
 split_part(split_part(q.value->>'instructions','about ',2),' ',1) AS label,
 (l.response->'answers'->q.key->>'noul')::float AS score
 FROM sample s JOIN logs l ON l.metadata->>'raw_post_id'=s.id
 CROSS JOIN LATERAL jsonb_each(l.request#>'{body,questions}') q
 WHERE l.type='jev' AND l.metadata->>'step'='enrich' AND q.key LIKE 'tag_%'
), matched AS (
 SELECT DISTINCT id,key FROM scores JOIN tags ON key=rtrim(label,'?')
 WHERE score>=0.8 AND enabled AND status='active' AND type='quality'
)
SELECT (SELECT count(*) FROM sample) AS articles,
 (SELECT count(DISTINCT id) FROM scores) AS with_tag_questions,
 (SELECT count(*) FROM scores WHERE score>=0.8) AS positive_scores,
 (SELECT count(*) FROM proposals) AS proposals,
 count(*) AS active_matches, count(p.key) AS retained,
 count(DISTINCT m.id) AS articles_with_matches
 FROM matched m LEFT JOIN proposals p USING (id,key);
