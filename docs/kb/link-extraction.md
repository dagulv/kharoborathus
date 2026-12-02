# Link extraction

**Status:** done
**Related:** [discovered-ingest](discovered-ingest.md), [search-discovery](search-discovery.md), [trust-model](trust-model.md)

## Summary

Trusted posts queue their outbound links in `discovery_posts` for discovered ingest. It runs inside `Discover`, in enrich's transaction. No AI is involved.

## Current state

- [discover.go](../../internal/adapter/search/discover.go): `Discover` queues the links of a trusted post before it handles events.
- [links.go](../../internal/adapter/search/links.go): parsing and filters, `outboundLinks` and `filterLinks`.
- [store.go](../../internal/adapter/search/store.go): `insertLinks` writes the rows.
- Post content is markdown with absolute links, because `SetMarkdown` in [extract.go](../../internal/core/service/source/extract.go) converts with `converter.WithDomain`.
- Links are queued even when discovered ingest is off.

## Design

1. When enrich saves a post, check if its source is enabled and `active`. Other posts queue no links.
2. Parse markdown links from `posts.content`.
3. Normalize: strip `utm_*` parameters and fragments. Drop URLs longer than 2000 bytes, which would break the unique URL indexes.
4. Skip a link when:
   - It is not http or https, or has no host.
   - It repeats a link already taken from the post.
   - Its host is the post's own domain, which is mostly navigation.
   - Its host is on the blocklist of social, video and file hosts, or a subdomain of one. The blocklist lives in code.
   - Its URL is already in `posts` or `discovery_posts`.
5. Insert the rest into `discovery_posts` with `from_post_id` and no query id.
6. After commit, enrich sends the new ids to discovered ingest with `EnqueueLink`.

Rules:

- Image links are not links. A linked image `[![alt](img)](href)` is skipped too.
- Own domain compares hosts, lowercased, without `www.`, scheme and port. A subdomain counts as another host.
- The post's age does not matter. Discovered ingest skips rows older than 7 days and rejects stale pages.
- Search results Jev keeps pass the same filters. See [search-discovery](search-discovery.md).

## Schema changes

`discovery_posts` in [001_init.sql](../../internal/migrations/001_init.sql). Its columns are listed in [discovered-ingest](discovered-ingest.md). An outbound link has `discovery_search_query_id` NULL.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| `maxLinkLength` | 2000 bytes | Longer URLs break the unique btree indexes on `url`. |

## Open questions

- Nothing caps the links per post. An earlier design capped them at 10 against link farms.
