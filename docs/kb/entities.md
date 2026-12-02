# Entities

**Status:** done
**Related:** [search-discovery](search-discovery.md), [categories](categories.md), [enrich](enrich.md), [tag-lifecycle](tag-lifecycle.md), [change-feed](change-feed.md)

## Summary

An entity is a specific topic posts can be about: a company, an organization, a technology, a product, a strategy or a concept. Entities are more specific than tags. Discovery needs an entity, and prefers the ones that already have posts. You can focus entities so they are always searched. See [the design](../superpowers/specs/2026-11-19-entities-design.md).

## Current state

- [004_entities.sql](../../internal/migrations/004_entities.sql): the tables, the depth query index and the backfill from discovery.
- [entity.go](../../internal/adapter/postgres/entity.go): extraction linking and promotion, the prompt keys, and the public reads `ListPublic` and `GetPublic`.
- [enrich](../../internal/core/service/enrich): extracts up to 8 entities per post and links them in the post's transaction.
- [discover.go](../../internal/adapter/search/discover.go): events resolve to linked entities and only active or focused ones create queries. Focused entities get a depth query through `QueueDepth` in [store.go](../../internal/adapter/search/store.go).
- [entities/route.go](../../internal/core/service/entities/route.go): the public `GET /entities` and `GET /entities/{key}`.
- [post.go](../../internal/adapter/postgres/post.go): `GET /posts?entity=<key>` through `entityFilter`, and `entities` on every post.
- [admin/entities.go](../../internal/core/service/admin/entities.go): the admin entity routes. The store side is `ListAdminEntities`, `GetAdminEntity`, `PatchEntity`, `SetEntityTags` and `MergeEntities` in entity.go.
- [admin entities pages](../../admin/src/routes/%28app%29/entities): a list with filters and switches, and an entity page with edits, tags and merge.
- `MergeTag` in [tag.go](../../internal/adapter/postgres/tag.go) copies a tag's entity links to the target before the tag is deleted.

## Design

**Extraction.** The enrich DeepSeek call returns at most 8 entities with `key`, `name`, `term`, `kind` and `tags`. The prompt lists up to 300 enabled keys. Focused go first, then active before proposed, then by strength.

**Linking.** In the post's transaction, for each extracted entity in order:

1. Drop it unless its `term` is in the article. A term of 3 characters or fewer must match a whole word.
2. Normalize the key like a tag key. Drop an unknown kind.
3. Resolve it by key, then alias, then term in any language.
4. A disabled entity adds nothing. Otherwise link the post and save the term under the post's language.
5. If nothing resolved and the post is trusted, create the entity as `proposed` with its listed tags that are enabled and active.
6. Untrusted posts link to existing entities and never create one.

Entities are locked in key order, so two posts cannot deadlock.

**Promotion.** A proposed entity becomes `active` once 3 linked posts from enabled, active sources on 2 distinct domains exist within 30 days. It is checked when a post links, so the post that tips it can already trigger a search.

**Strength.** The number of posts linked in the last 30 days, from any source. It is computed on read and never stored.

**Discovery.** See [search-discovery](search-discovery.md).

- An event's entity must be one of the post's linked entities.
- A trusted post starts an event search only for an active or focused entity.
- A trusted post linking a focused entity queues a depth search, linked to that post.
- Turning focus on in the admin also queues one, through `queueFocusDepth`. It links the entity's newest post. An entity without posts gets none until its first trusted post.
- An entity gets at most one depth search per 7 days.
- When searches are held back, event queries go before depth queries. Then focused entities go first, then the strongest.

**Public API.**

- `GET /entities` answers active, enabled entities with `id`, `key`, `name`, `kind`, `terms`, `tags` and `strength`. Status, focus and enabled stay out. It is ordered by strength, then key, and never null.
- Filters are `kind`, `tag`, `category`, `limit` and `offset`. The limits are the posts route's.
- `tags` holds enabled, active tags only. The `tag` and `category` filters count those too.
- `id` is a UUID that never changes, so a merge can point at the target. A `GET /entities/{key}` answer has it too.
- `GET /entities/{key}` answers one entity. An alias key gives its target. An unknown, proposed or disabled entity gives 404.
- `GET /posts?entity=<key>` keeps posts linked to the entity. Repeating it needs every entity, like `tag`. At most 10 distinct keys. A proposed, disabled or unknown key gives an empty list.
- A post carries `entities`, the keys of its enabled, active linked entities ordered by key.
- A post also carries `fetchedAt` and `source`, see [change-feed](change-feed.md) and [trust-model](trust-model.md). `fetchedAt` is when its content first arrived.

**Admin.**

- `GET /admin/entities` filters by `kind`, `status`, `focus` and `search`, 50 a page. It orders by focus, then strength, then key.
- `search` matches key, name and terms.
- `GET /admin/entities/{key}` adds aliases, trusted support and the entity's last 20 queries. An alias key gives 404.
- `PATCH /admin/entities/{key}` takes any of `enabled`, `focus`, `kind` and `name`. It answers 204, 400 or 404.
- `PUT /admin/entities/{key}/tags` replaces the entity's tags. An unknown tag gives 400.
- `POST /admin/entities/merge` takes `from` and `to`. The same key gives 400, an unknown one 404.
- `GET /admin/posts?entity=<key>` lists the entity's posts.

**Merge.** Merging tag `from` into `to` copies `from`'s entity links to `to` before `from` is deleted.

Merging entity `from` into `to` runs in one transaction:

- Posts, terms and tags move to `to`, skipping duplicates.
- Aliases point to `to`, and `from` becomes an alias.
- Search queries of `from` are renamed to `to`.
- `to` is focused if either was.
- `from` is deleted, and `to` is checked for promotion.
- The feed gets `post_entity` changes for the moved and removed links, `entity removed` for `from` with `mergedInto`, and `entity updated` for `to`.

Promotion and admin edits to `enabled`, `kind`, `name` and tags also reach the feed, see [change-feed](change-feed.md).

## Schema changes

```sql
CREATE TABLE entities (key TEXT PRIMARY KEY, name TEXT NOT NULL, kind TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'proposed', enabled BOOLEAN NOT NULL DEFAULT true, focus BOOLEAN NOT NULL DEFAULT false, created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE entity_aliases (alias TEXT PRIMARY KEY, key TEXT NOT NULL REFERENCES entities (key) ON DELETE CASCADE, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), CHECK (alias <> key));
CREATE TABLE entity_terms (key TEXT NOT NULL REFERENCES entities (key) ON DELETE CASCADE, lang TEXT NOT NULL, term TEXT NOT NULL, PRIMARY KEY (key, lang, term));
CREATE TABLE entity_tags (entity TEXT REFERENCES entities (key) ON DELETE CASCADE, tag TEXT REFERENCES tags (key) ON DELETE CASCADE, PRIMARY KEY (entity, tag));
CREATE TABLE post_entities (post_id UUID REFERENCES posts (id) ON DELETE CASCADE, entity TEXT REFERENCES entities (key) ON DELETE CASCADE, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY (post_id, entity));
```

All of it is in [004_entities.sql](../../internal/migrations/004_entities.sql). Depth queries repeat the same text weekly, so the unique index on `discovery_search_queries.query` leaves out `action = 'depth'`. The migration also backfills entities from the entities discovery already recorded.

## Deploy and rollback

The migration drops `UNIQUE (query)` on `discovery_search_queries`. The pre-entities `insertQuery` uses `ON CONFLICT (query)` and fails against the partial index. So event discovery breaks until the new api runs.

- Deploy the api right after the migration. CI migrates before the deploy.
- Prefer a time outside DeepSeek's off-peak enrich window.
- A rollback of the api to a pre-entities image breaks event discovery the same way.
- Before such a rollback, remove the depth rows: `DELETE FROM discovery_search_queries WHERE action = 'depth'`. Or dedupe them. Then restore `UNIQUE (query)`.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Entities per post | 8, `maxEntities` | A post names more topics than it has themes. |
| Entity keys in prompt | 300, `maxEntityPromptKeys` | Same cap as tags. |
| Whole-word terms | 3 characters or fewer, `maxWholeWordTermRune` | So a short term does not match inside a word. |
| Strength window | 30 days | A month shows a topic is live. |
| Promotion | 3 trusted posts, 2 domains, 30 days | Independent sources, like tag promotion. |
| Depth window | 7 days, `dedupeWindow` | Same as the event dedupe. |
| Depth freshness | `pm`, `depthFreshness` | A week between searches, a month of material. |
| Depth searches a day | 50, `dailyDepthBudget` | About a sixth of the 322 cap, so events keep priority. |
| Name length | 200 characters, `maxEntityName` | Long official names. |
| Entity filters per request | 10, `maxEntities` in the posts route | Each one adds a subquery to the feed query. |
| Admin page size | 50, `adminPageSize` | Shared with the admin posts list. |

## Open questions

- None.
