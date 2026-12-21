# Discovered ingest

**Status:** done
**Related:** [search-discovery](search-discovery.md), [link-extraction](link-extraction.md), [classifier-gate](classifier-gate.md), [source-lifecycle](source-lifecycle.md), [post-linking](post-linking.md)

## Summary

Turns `discovery_posts` rows into raw posts with step 1's stages: fetch, extract, markdown, language, simhash and the quality check. Accepted raw posts then go through enrich like any other.

## Current state

- [discovered.go](../../internal/core/service/source/discovered.go) claims the newest eligible pending link directly from PostgreSQL.
- [discovered.go](../../internal/adapter/postgres/discovered.go): `DiscoveredStore` reads pending rows and sets their status.
- [resync.go](../../internal/core/service/source/resync.go): an admin resync queues the same raw post for [ingestion](../../internal/core/service/source/ingest.go) with the same discovery checks.
- [main.go](../../cmd/main.go) does not start the worker without Jev, since then every page would be accepted.

## Design

One transaction per link. Shared ingestion workers fetch the queued articles. Site fetches have no cap. Only the external APIs are limited.

1. Skip rows that are not `pending` or older than 7 days. Older links are stale news and stay `pending`.
2. Lock the link and enqueue its URL in `raw_posts` with `discovery_post_id` in one transaction. This ID survives redirects. A url another raw post already holds is `duplicate`. A raw post that stopped before it had content can be claimed again.
3. A domain whose sources are all disabled or deleted is `failed`, before any request.
4. Fetch through the shared per-host pacer. Redirects are followed. A fetch error is `failed`.
5. The raw post moves to the final url. If another raw post has it, the row is `duplicate`. The final url's domain decides everything after the fetch.
6. No content is `rejected`, and the raw post is `missing`. A page dated more than 7 days back is `rejected`. Undated pages pass.
7. A blocked final domain is `failed`.
8. Use the domain's oldest enabled, undeleted source. Otherwise create a `proposed` page source and record the referring post in `source_discovered_by_post`.
9. Convert to markdown, detect the language and compute the simhash.
10. Saving content marks the raw post `extracted` and the link `accepted` in the same transaction.
11. Run step 1's quality check: the simhash duplicate check, then Jev's article check. An accepted raw post goes to enrich.

Rules:

- `accepted` means stored as a raw post. The raw post holds the quality outcome.
- Fetch errors set `failed` without retries. Database errors leave the row `pending`.
- A Jev error leaves the raw revision extracted until its next attempt or final failure.
- A proposed source is enabled only so it is not blocked. It is neither scraped nor trusted, so its posts queue no links and create no queries.
- Language comes from the content when it is clearly Swedish or English, else `<html lang>`, else the source's language.
- After a crash the pending raw post becomes eligible when its ten-minute lease expires. The link cannot start another fetch while it has a raw post.
- A resync with override lets a page older than 7 days pass.
- The origin of a discovered post is `raw_posts.discovery_post_id` and the row's `from_post_id`. `discovery_related_posts` is not written. See [post-linking](post-linking.md).

## Schema changes

In [001_init.sql](../../internal/migrations/001_init.sql):

- `discovery_posts`: `id`, `url` unique, `from_post_id`, `discovery_search_query_id`, `status`, `created_at`, `checked_at`. Status is `pending`, `accepted`, `rejected`, `duplicate` or `failed`.
- `source_discovered_by_post`: `source_id`, `post_id`.

[002_post_trace.sql](../../internal/migrations/002_post_trace.sql) adds `raw_posts.discovery_post_id` and lets a raw post exist without a source or content.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| `discoveredWindow` | 7 days | Older links and pages are stale news. |

## Open questions

- No `robots.txt` check yet.
