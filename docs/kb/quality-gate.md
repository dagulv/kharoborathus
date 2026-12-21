# Quality gate

**Status:** done
**Related:** [enrich](enrich.md), [classifier-gate](classifier-gate.md), [discovered-ingest](discovered-ingest.md), [trust-model](trust-model.md), [architecture](architecture.md)

## Summary

Step 1 asks Jev whether each raw post is an article before enrich sees it. Listings, product pages and other junk stop as `rejected`, so they never reach DeepSeek or the feed.

## Current state

- [quality.go](../../internal/core/service/source/quality.go): `checkQuality` runs the near-duplicate check, then the Jev `article` question.
- [worker.go](../../internal/core/service/article/worker.go) handles both first attempts and retries for every input.
- [article_work.go](../../internal/adapter/postgres/article_work.go) handles claims, retries and final quality decisions.

## Design

The [article lifecycle](architecture.md) records the current revision’s progress separately from the visible post.

**Flow**

1. Step 1 claims a raw post as `pending`, then fetches, extracts and saves its content as `extracted`. This immediately makes it eligible for evaluation.
2. A match against an accepted or published representative from the last seven days sets `duplicate`.
3. A resync with override accepts the post without asking Jev. Only a rejected post can be resynced this way.
4. Without a Jev key the check is off. Sourced posts pass after duplicate checks. Discovered articles awaiting classification wait for Jev to return. New discovered ingest and search discovery are off.
5. Otherwise Jev gets the `article` question on the title and the first 60,000 characters of markdown.
6. A score of 0.8 or more sets `accepted`. A lower score sets `rejected`.
7. Enrichment claims accepted rows directly from PostgreSQL.

**Retry**

1. Workers claim due `extracted` rows in order of eligibility.
2. During a provider outage each affected worker pauses for one minute. Outages do not consume the article's retry budget.
3. Individual failures delay only that article. The delay doubles from one minute up to 64 minutes. Ten counted failures stop the revision.
4. An accepted article that exhausts enrichment retries or completes a resync releases its copies for evaluation.

Rules:

- An error never counts as a quality rejection.
- Each outcome is a trace step, `duplicate_check` and `quality_check`, with the score and threshold.
- Only accepted revisions proceed to enrichment.

## Schema changes

`raw_posts.status` and `raw_posts.simhash` are in [001_init.sql](../../internal/migrations/001_init.sql). [002_post_trace.sql](../../internal/migrations/002_post_trace.sql) adds the `missing` status and lets `raw_posts.content` be NULL until the fetch. `posts` has no status column.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Article threshold | 0.8 | `articleThreshold`, same as the tag threshold. |
| Article text | 60,000 characters | `maxArticleState`. |
| Duplicate window | 7 days | `duplicateWindowDays`. |
| Duplicate distance | 3 bits | `maxDuplicateDistance`. |
| Attempt lease | 10 minutes | Another worker can recover interrupted work. |

## Open questions

- Whether a source's rejection rate should set `flagged`. Nothing sets it today, see [classifier-gate](classifier-gate.md).
