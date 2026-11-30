# Trust model

**Status:** done
**Related:** [source-lifecycle](source-lifecycle.md), [discovered-ingest](discovered-ingest.md), [enrich](enrich.md), [entities](entities.md), [tag-lifecycle](tag-lifecycle.md), [search-discovery](search-discovery.md), [change-feed](change-feed.md)

## Summary

Trust belongs to sources, and posts inherit it. A source is trusted when it is enabled and its status is `active`. Proposed, flagged and disabled sources are untrusted. Discovered sources start proposed and stay untrusted until you approve them.

## Current state

- `PostStore.Trusted` in [post.go](../../internal/adapter/postgres/post.go) and `postSource` in [store.go](../../internal/adapter/search/store.go) read trust as `enabled AND status = 'active'`.
- [sourced.go](../../internal/core/service/source/sourced.go) and [ruled.go](../../internal/core/service/source/ruled.go) only fetch enabled, active sources. A sync or backfill of any other source returns 409, see [route.go](../../internal/core/service/source/route.go).
- [enrich.go](../../internal/core/service/enrich/enrich.go) saves tag proposals only for trusted posts, and passes trust to entity linking.
- [discover.go](../../internal/adapter/search/discover.go) queues outbound links and new searches only for trusted posts.
- Tag and entity promotion count only posts from enabled, active sources, in [tag.go](../../internal/adapter/postgres/tag.go) and [entity.go](../../internal/adapter/postgres/entity.go).
- No code sets `flagged` yet, see [source-lifecycle](source-lifecycle.md).

## Design

| | Trusted | Untrusted |
|---|---|---|
| Source status | enabled and `active` | `proposed`, `flagged` or disabled |
| Fetched at its rate, synced, backfilled | Yes | No |
| Quality check | Duplicate and Jev article check | The same |
| Saves tag proposals | Yes | No |
| Counts toward tag and entity promotion | Yes | No |
| Creates proposed entities | Yes | No, links existing ones only |
| Queues its outbound links | Yes | No |
| Starts event and depth searches | Yes | No, joins a recent event a trusted post found |

Rules:

- Only trusted posts shape the tag and entity vocabulary. Otherwise untrusted content could steer what gets searched and kept.
- A deleted source is never trusted. A check constraint keeps deleted sources disabled.
- A discovered link on a domain with a usable source joins that source. Its post is trusted when that source is.
- Crawl depth has no fixed limit. Posts from a proposed source queue no links, so each hop needs an approval.
- Entity strength counts posts from any source. Only promotion needs trusted posts.
- Trust is read through `posts.source_id` or `raw_posts.source_id`.
- Every post carries `source` with `trusted`, `status` and `origin`. `origin` is `discovered` for a source with a discovering post, else `manual`.
- A new source and every approve or disable reach the feed as source changes, see [change-feed](change-feed.md). Consumers apply them to posts from that source.

## Schema changes

In [001_init.sql](../../internal/migrations/001_init.sql):

- `sources.enabled`, default false, and `CHECK (deleted_at IS NULL OR NOT enabled)`.
- `sources.status`: `proposed`, `active` or `flagged`, default `active`.
- `source_discovered_by_post` links a proposed source to the post its link came from. It replaces the dropped `sources.origin`.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Manual source status | `active` | The column default. `CreateSource` sets `enabled = true`. |
| Discovered source status | `proposed`, enabled | `CreateProposed`. Enabled so its domain is not blocked. |

## Open questions

- None.
