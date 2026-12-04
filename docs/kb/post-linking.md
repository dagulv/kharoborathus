# Post linking

**Status:** designed
**Related:** [search-discovery](search-discovery.md), [discovered-ingest](discovered-ingest.md), [link-extraction](link-extraction.md)

## Summary

Relations between two posts are meant to be rows in `discovery_related_posts`. The table exists, but nothing writes or reads it. Other tables hold what the relations would say. Duplicates keep `raw_posts.duplicate_of` and events group posts, see [events](events.md).

## Current state

- `discovery_related_posts` is in [001_init.sql](../../internal/migrations/001_init.sql). `DiscoveryRelatedPost` in [post.go](../../internal/core/domain/post.go) is unused.
- Near duplicates are caught by a simhash check in step 1, see below. A duplicate never becomes a post. It keeps `raw_posts.duplicate_of`, so the `duplicate_of` relation below is built there and not in this table.
- The `same_event` relation is built as events. `event_posts` holds the members, see [events](events.md).
- Posts about the same event also share a row in `discovery_search_query_posts`. See [search-discovery](search-discovery.md).
- A discovered post's origin is `raw_posts.discovery_post_id` and that row's `from_post_id`. See [discovered-ingest](discovered-ingest.md).
- The feed groups nothing. Every post is listed flat.
- Not built: writing `discovered` or any other relation to this table.

## Design

### Duplicate check in step 1

Built. Catches wire copies, for example a TT article republished on several sites.

1. `SetSimhash` in [simhash.go](../../internal/core/service/source/simhash.go) computes a 64-bit simhash of the content before it is saved.
2. `checkQuality` in [quality.go](../../internal/core/service/source/quality.go) calls `RawPostStore.FindDuplicate` in [raw_post.go](../../internal/adapter/postgres/raw_post.go) before Jev's article check.
3. `FindDuplicate` looks for the earliest raw post within 7 days whose simhash differs by 3 bits or fewer. A match that is a duplicate gives its original.
4. A match sets the raw post to `duplicate` and stores the original in `duplicate_of`. It is never enriched, so it never becomes a post.

Rules:

- The text is the markdown content with link targets removed, so `[text](url)` keeps `text`.
- Words are lowercased runs of letters and digits. Shingles are 3 words, hashed with FNV-64a. Fewer than 3 words form one shingle.
- Content without words stores no simhash and is never a duplicate. Otherwise every image-only post would match every other.
- Earlier means an older `raw_posts.created_at`, then a lower id. `created_at` is set when the content is saved.
- The check covers every raw post, sourced or discovered, whatever its status or source.
- A manual override on resync does not skip it.
- The uint64 hash is stored as its bit pattern in a signed `BIGINT`, so negative values are normal. Enrich copies it to `posts.simhash`, which nothing reads yet.

### Relations

Only `duplicate_of` and `same_event` have an equivalent, and not in this table. The planned relations:

| Relation       | From       | To                                  | Metadata                                       |
| -------------- | ---------- | ----------------------------------- | ---------------------------------------------- |
| `discovered`   | Post found | Post whose link or search led to it | `via`: `link` or `search`. `query` for search. |
| `same_event`   | Newer post | Earliest post of the event          | `entity`, `action`                             |
| `duplicate_of` | Newer post | Earliest near-identical post        | `distance` in bits                             |

Rules:

- Links point from the newer post to the older one. The older post anchors a group.
- A pair can have several relations. A search hit is often both `discovered` and `same_event`.
- `follows_up` and `translation_of` from the schema comment stay unused until needed.

## Schema changes

In [001_init.sql](../../internal/migrations/001_init.sql):

- `discovery_related_posts`: `from_post_id`, `to_post_id`, `relation`, `metadata`, `created_at`. The primary key is `(from_post_id, to_post_id, relation)`, and a post cannot link to itself.
- `raw_posts.simhash` and `posts.simhash`, with `posts_simhash_idx`.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| `shingleSize` | 3 words | Common for near-duplicate text. |
| `maxDuplicateDistance` | 3 of 64 bits | Wire copies with small edits. |
| `duplicateWindowDays` | 7 days | News events are short-lived. |

## Open questions

- Should `discovery_related_posts` be dropped or kept for `discovered`? Events and `duplicate_of` cover the other relations.
- Entity spelling varies, like `Volvo Cars` and `Volvo Personvagnar`. Entity aliases and terms now resolve some of these. See [entities](entities.md).
