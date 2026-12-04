# Quality gate

**Status:** done
**Related:** [enrich](enrich.md), [classifier-gate](classifier-gate.md), [discovered-ingest](discovered-ingest.md), [trust-model](trust-model.md), [architecture](architecture.md)

## Summary

Step 1 asks Jev whether each raw post is an article before enrich sees it. Listings, product pages and other junk stop as `rejected`, so they never reach DeepSeek or the feed.

## Current state

- [quality.go](../../internal/core/service/source/quality.go): `checkQuality` runs the near-duplicate check, then the Jev `article` and `urgent` questions in one request.
- [sourced.go](../../internal/core/service/source/sourced.go): the check is the last stage of the source pipeline. `saveStatus` stores the status and the urgency score together.
- [discovered.go](../../internal/core/service/source/discovered.go): discovered links run the same check after their fetch.
- [resync.go](../../internal/core/service/source/resync.go): an admin resync runs the check again.
- [retry.go](../../internal/core/service/source/retry.go): `retryPending` rechecks pending posts every minute.
- [raw_post.go](../../internal/adapter/postgres/raw_post.go): `FindDuplicate`, `ListPending`, `SetStatus` and `SaveStatus`.

## Design

**Status.** `raw_posts.status` is `pending`, `accepted`, `rejected`, `duplicate`, `failed` or `missing`. The check sets `accepted`, `rejected` or `duplicate`. `posts` has no status column. Enrich turns accepted raw posts into posts.

**Flow**

1. Step 1 claims a raw post as `pending`, then fetches, extracts and saves its content.
2. A raw post from the last 7 days within simhash distance 3 makes it `duplicate`. It keeps a pointer to its original in `raw_posts.duplicate_of`, see [events](events.md).
3. A resync with override accepts the post without asking Jev. Only a rejected post can be resynced this way.
4. Without a Jev key the check is off. Every post that is not a duplicate is accepted. Discovered ingest and search discovery are off too.
5. Otherwise Jev gets the `article` question on the title and the first 60,000 characters of markdown.
6. A score of 0.8 or more sets `accepted`. A lower score sets `rejected`.
7. An accepted id goes to enrich without blocking. A full queue leaves it for enrich's catch-up job.

**Urgency**

1. The same Jev request carries a second question, `urgent`. It runs on the same title and markdown.
2. The instructions read: "Is this news a reader would need within the hour: a new event, decision, result or announcement, published while it is still unfolding?"
3. True means "A fresh report of something that just happened or was just announced."
4. False means "Analysis, opinion, background, guides, features, or coverage of something days old."
5. The score is saved as `raw_posts.urgency`, in the same write as the status. A rejected post keeps its score too.
6. Urgency never decides acceptance. Only the `article` score does.
7. The score stays NULL when the check did not run. That covers no Jev key, a manual override and a duplicate.
8. The score is also in the `quality_check` step output as `urgency`. Enrich reads it, see [enrich](enrich.md).
9. A resync clears the score with `Reclaim`, then the check sets it again.
10. Jev fails the whole request when any answer is missing. So a missing urgency answer is an error and leaves the post `pending`.

**Retry**

1. Every minute, `retryPending` takes up to 20 pending posts with content, older than 5 minutes, oldest first.
2. It stops the batch while Jev is unavailable, so an outage costs one call a tick.
3. A post Jev fails on is skipped and stays `pending`, so it cannot block the posts behind it.

Duplicates:

- The status stays next to `duplicate_of`. Every worker, the retry job and the admin filter read the status, and a duplicate needs a final state that is neither accepted nor rejected.
- `duplicate_of` can be empty while the status is `duplicate`. That covers rows from before events, and rows whose original was deleted.
- No constraint ties the two. The old api's resync sets a duplicate back to `pending` without clearing the pointer.
- A duplicate is never enriched and never becomes a post. It is served with the post its original became.
- `SaveStatus` writes the status, the urgency and the pointer together.
- The `duplicate_check` step output carries `duplicateOf`.

Rules:

- An error never rejects a post. It leaves the post `pending`.
- Each outcome is a trace step, `duplicate_check` and `quality_check`, with the score and threshold.
- Enrich reads only `accepted` raw posts, and `failed` ones under 10 retries. Junk never gets a summary, tags, entities or events.

## Schema changes

`raw_posts.status` and `raw_posts.simhash` are in [001_init.sql](../../internal/migrations/001_init.sql). [002_post_trace.sql](../../internal/migrations/002_post_trace.sql) adds the `missing` status and lets `raw_posts.content` be NULL until the fetch. [006_urgency.sql](../../internal/migrations/006_urgency.sql) adds `raw_posts.urgency`. [008_events.sql](../../internal/migrations/008_events.sql) adds `raw_posts.duplicate_of`. `posts` has no status column.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Article threshold | 0.8 | `articleThreshold`, same as the tag threshold. |
| Urgency threshold | 0.8 | `urgencyThreshold` in enrich, see [enrich](enrich.md). |
| Article text | 60,000 characters | `maxArticleState`. |
| Duplicate window | 7 days | `duplicateWindowDays`. |
| Duplicate distance | 3 bits | `maxDuplicateDistance`. |
| Retry batch | 20 posts a minute | `retryBatch`. |
| Retry gap | 5 minutes | `retryGap`. |

## Open questions

- Whether a source's rejection rate should set `flagged`. Nothing sets it today, see [classifier-gate](classifier-gate.md).
