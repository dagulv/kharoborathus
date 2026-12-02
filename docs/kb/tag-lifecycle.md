# Tag lifecycle

**Status:** in progress
**Related:** [enrich](enrich.md), [categories](categories.md), [trust-model](trust-model.md), [classifier-gate](classifier-gate.md), [change-feed](change-feed.md)

## Summary

DeepSeek proposes new tags while enriching trusted posts. A proposed tag goes live once enough trusted posts on enough domains carry it. Duplicates become aliases through a manual merge.

## Current state

- [001_init.sql](../../internal/migrations/001_init.sql): `tags`, `tag_aliases` and `tag_terms`. `posts.tags TEXT[]` holds keys with no foreign key.
- [enrich.go](../../internal/core/service/enrich/enrich.go): asks DeepSeek for proposals, saves them for trusted posts and promotes in the post's transaction.
- [tags.go](../../internal/core/service/enrich/tags.go): two-stage Jev scores categories, then classifiable tags.
- [tag.go](../../internal/adapter/postgres/tag.go): `ClassifiableTags`, `SaveProposals`, `PromoteTags`, `MergeTag` and the admin `TagOverview`.
- [admin/tags.go](../../internal/core/service/admin/tags.go): `GET /admin/tags`, `PATCH /admin/tags/{key}` and `POST /admin/tags/merge`.
- Not built: the duplicate and consistency checks at promotion, broadness and `gate`, backfill of a promoted tag onto older posts, and dormancy. `tag_proposals`, `tag_checked`, `tags.gate`, `tags.match_rate` and `tags.last_matched_at` do not exist.

## Design

States: `proposed` and `active`. A merged tag becomes an alias.

`enabled` is your manual switch. Jev only scores enabled tags. A proposal for a disabled key adds nothing, so a disabled tag is never re-proposed. The lifecycle never changes `enabled`.

1. **Propose.**
   - The enrich DeepSeek call returns up to 5 tags, each with `key`, `term` and `categories`.
   - The prompt asks for topic tags only, with no sentiment or market direction. It lists up to 300 existing keys, active first.
   - Keys are normalized and remapped through `tag_aliases`.
   - Only trusted posts save proposals. A trusted post's source is enabled and `active`.
   - A new key becomes a `proposed` tag. Only the creating proposal sets its categories, see [categories](categories.md).
   - A proposed key gets its term in the post's language and goes on the post. Active and disabled keys add nothing, since Jev decides active ones.
2. **Classify.**
   - Jev scores classifiable tags on each post after a category stage, see [categories](categories.md).
   - A classifiable tag is enabled and either active, or proposed and recent. Recent means created, or carried by a post, within 30 days.
   - A score of 0.8 or more adds the key to `posts.tags`.
   - A stale proposal drops out of Jev without a cleanup job. It stays in `tags`.
3. **Promote.**
   - After the post is inserted, `PromoteTags` checks each proposed key on it.
   - A key becomes `active` once 5 posts carry it, from enabled and active sources, on 3 distinct domains, created within 30 days.
   - Keys are locked in key order, so two posts cannot deadlock.
   - A promoted tag keeps its terms and categories.
4. **Feed.** A new proposal, a promotion and a switch of `enabled` reach the feed as tag changes, see [change-feed](change-feed.md).
5. **Show.** `posts.tags` holds active and proposed keys. `GET /posts` shows only enabled, active ones. The feed carries every key, see [change-feed](change-feed.md).
6. **Merge.** `MergeTag` folds tag `from` into an existing tag `to`, in one transaction:
   - It copies `from`'s terms, categories and entity links to `to`.
   - It rewrites `posts.tags` with `array_replace` and drops duplicates.
   - It moves `from`'s aliases to `to` and adds `from` as an alias.
   - It deletes `from`.
   - It records `tag removed` for `from` with `mergedInto`, and `tag updated` for `to`. It records no post changes, so consumers apply `mergedInto` to the posts they hold.
7. **Type.** `tags.type` is `quality` or `sentiment`, and new tags get `quality`. Active quality tags are listed to the events prompt as action keys.

## Schema changes

All in [001_init.sql](../../internal/migrations/001_init.sql):

```sql
CREATE TABLE tags (key TEXT PRIMARY KEY, enabled BOOLEAN NOT NULL DEFAULT true, status TEXT NOT NULL DEFAULT 'active', type TEXT NOT NULL DEFAULT 'quality', created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE tag_aliases (alias TEXT PRIMARY KEY, key TEXT NOT NULL REFERENCES tags (key) ON DELETE CASCADE, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), CHECK (alias <> key));
CREATE TABLE tag_terms (key TEXT NOT NULL REFERENCES tags (key) ON DELETE CASCADE, lang TEXT NOT NULL, term TEXT NOT NULL, matcher tsquery GENERATED ALWAYS AS (...) STORED, PRIMARY KEY (key, lang, term));
```

`matcher` is a stemmed `phraseto_tsquery` per language. [003_categories.sql](../../internal/migrations/003_categories.sql) seeds 137 tags as active.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Tag proposals per post | 5 | `maxProposals`. |
| Tag keys in prompt | 300 | `maxTagKeys`. |
| Tag threshold | 0.8 | `tagThreshold`. |
| Proposed tag recency | 30 days | Stale proposals stop costing Jev. |
| Promotion | 5 trusted posts, 3 domains, 30 days | Filters one-off inventions and single-site jargon. |
| Tag key | 1 to 40 characters | `validTagKey` in the admin. |
| Tag cache TTL | 1 minute | `tagCacheTTL`. |

## Open questions

- Whether promotion needs a duplicate check against active terms, now that merge is manual.
- Whether unused tags should go dormant to cut Jev cost.
- Whether a promoted tag should be backfilled onto recent posts.
