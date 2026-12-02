# Enrich

**Status:** done
**Related:** [categories](categories.md), [quality-gate](quality-gate.md), [search-discovery](search-discovery.md), [tag-lifecycle](tag-lifecycle.md), [trust-model](trust-model.md), [entities](entities.md)

## Summary

Step 2 of the event chain. Turns each accepted raw post into a post with a summary, tags and entities, and runs discovery, off peak. See [the design](../superpowers/specs/2026-11-08-enrich-design.md).

## Current state

- [enrich.go](../../internal/core/service/enrich/enrich.go): `Enrich` handles one raw post id.
- [run.go](../../internal/core/service/enrich/run.go): 5 workers read accepted ids from step 1, and a catch-up job ticks through DeepSeek's schedule.
- [prompts/enrich.md](../../internal/core/service/enrich/prompts/enrich.md): one DeepSeek prompt for the summary, tag proposals, entities and events.
- [tags.go](../../internal/core/service/enrich/tags.go): two-stage Jev scores categories, then classifiable tags.
- Stores: [raw_post.go](../../internal/adapter/postgres/raw_post.go), [post.go](../../internal/adapter/postgres/post.go), [tag.go](../../internal/adapter/postgres/tag.go), [entity.go](../../internal/adapter/postgres/entity.go).

## Design

1. Step 1 stores `raw_posts.content` as JSON with `content`, `title`, `authors` and `posted_at`, and `lang` as its primary subtag. Content that is clearly Swedish or English overrides the declared language.
2. Step 1's last stage sends each accepted id to step 2 without blocking. A full queue drops it for the catch-up job.
3. `Enrich` takes a raw post that is `accepted`, or `failed` with fewer than 10 retries. It skips one whose url has a post updated since the raw post was made. A stale post is overwritten in place. Outside the off-peak window it leaves the post alone.
4. Jev runs in two stages before DeepSeek, see [categories](categories.md). Categories score first, and 0.5 or more matches. A tag whose categories all missed is dropped. The other classifiable tags score next, and 0.8 or more tags the post. Both stages ask in batches of 50. A classifiable tag is enabled and active, or proposed and recent. Without Jev, posts get proposed keys only.
5. One DeepSeek call returns the summary, up to 5 tag proposals, up to 8 entities and up to 5 events.
6. One transaction:
   - Trusted posts save their proposals: new keys become `proposed` tags with their categories, and proposed keys get their term and go on the post.
   - The post is saved. An empty summary falls back to a 280-character excerpt.
   - Proposed tags on the post are checked for promotion.
   - Entities are linked, see [entities](entities.md).
   - `Discover` runs with the linked entities.
7. After commit, new search query ids go to step 4, and new outbound link ids go to discovered ingest.
8. The catch-up job ticks each minute of the off-peak window. It takes up to 20 raw posts older than 5 minutes, fewest retries first, and stops at the first error.

Rules:

- Any error, from Jev, DeepSeek or the database, sets the raw post `failed` and adds one to `retry_count`. A closed schedule and shutdown do not count.
- Step 1 also sets `failed` on a fetch failure. Discovered ingest sets it on a blocked domain or source, or a url without a base url. Those raw posts have no content, so the catch-up job never takes them.
- Step 1's quality errors stay `pending`. Step 1 rechecks them every minute, up to 20 older than 5 minutes. It stops while Jev is unavailable and skips a post Jev fails on.
- `posts.tags` holds active and proposed keys. The feed shows only enabled, active ones. Promotion counts support from proposed ones.

## Schema changes

`raw_posts.content` is `JSONB`, `raw_posts.meta_content` is gone and `raw_posts.retry_count` is new, in [001_init.sql](../../internal/migrations/001_init.sql). `posts.updated_at` in [002_post_trace.sql](../../internal/migrations/002_post_trace.sql) marks the last enrich write. Entity tables are in [004_entities.sql](../../internal/migrations/004_entities.sql).

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Summary | 1 to 3 sentences, by article length | No hard cap. The feed shows it under the title. |
| Excerpt fallback | 280 characters, `excerptLen` | Old excerpt. |
| Tag proposals | 5, `maxProposals` | Old tag generator. |
| Entities | 8 | See [entities](entities.md). |
| Jev category threshold | 0.5, `categoryThreshold` | Recall over precision. |
| Jev tag threshold | 0.8, `tagThreshold` | Old tagger. |
| Jev questions per request | 50, `tagsPerRequest` | Shared by both stages. |
| Catch-up | 20 a minute, 5-minute gap, `catchUpBatch` and `catchUpGap` | Old worker batch. |
| Workers | 5, `workers` | Same as the source pipeline. |
| Queue | 100, `Queue` | A full queue drops to the catch-up job. |
| Max retries | 10, `maxRetries` | Your pick. |

## Open questions

- None.
