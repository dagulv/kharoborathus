# Entities

**Status:** done
**Related:** [roadmap](roadmap.md), [search-discovery](search-discovery.md), [categories](categories.md), [enrich](enrich.md), [tag-lifecycle](tag-lifecycle.md), [change-feed](change-feed.md)

## Summary

An entity is a specific topic posts can be about: a company, an organization, a technology, a product, a strategy, a concept or a private person with a business role or public office. Entities are more specific than tags. Discovery needs an entity, and prefers the ones that already have posts. You can focus entities so they are always searched. Each post link also carries a relevance and a sentiment. See [the design](../superpowers/specs/2026-11-19-entities-design.md) and [the relevance design](../superpowers/specs/2026-12-04-relevance-sentiment-design.md).

## Current state

- [004_entities.sql](../../internal/migrations/004_entities.sql): the tables, the depth query index and the backfill from discovery.
- [010_relevance.sql](../../internal/migrations/007_relevance.sql): the two score columns on `post_entities`, and the change feed snapshot with them.
- [entity.go](../../internal/adapter/postgres/entity.go): extraction linking and promotion, the prompt keys, and the public reads `ListPublic` and `GetPublic`.
- [enrich](../../internal/core/service/enrich): extracts up to 5 entities per post, each with a relevance and a sentiment, and links them in the post's transaction.
- [discover.go](../../internal/adapter/search/discover.go): events resolve to linked entities and only active or focused ones, linked relevantly, create queries. Focused entities get a depth query through `QueueDepth` in [store.go](../../internal/adapter/search/store.go).
- [entities/route.go](../../internal/core/service/entities/route.go): the public `GET /entities` and `GET /entities/{key}`.
- [post.go](../../internal/adapter/postgres/post.go): `GET /posts?entity=<key>` through `entityFilter`, and `entities` on every post. The `minRelevance` filter is parsed in [posts/route.go](../../internal/core/service/posts/route.go).
- [admin/entities.go](../../internal/core/service/admin/entities.go): the admin entity routes. The store side is `ListAdminEntities`, `GetAdminEntity`, `PatchEntity`, `SetEntityTags` and `MergeEntities` in entity.go.
- [admin entities pages](../../admin/src/routes/%28app%29/entities): a list with filters and switches, and an entity page with edits, tags and merge.
- `MergeTag` in [tag.go](../../internal/adapter/postgres/tag.go) copies a tag's entity links to the target before the tag is deleted.

## Design

**Extraction.** The enrich DeepSeek call returns at most 5 entities, most relevant first. Each has `key`, `name`, `term`, `kind`, `tags`, `relevance` and `sentiment`. The prompt lists up to 300 enabled keys. Focused go first, then active before proposed, then by strength.

The prompt asks for entities the article mentions in context too, not only ones it is about. The scores say which is which. Generic words and places stay out. With [graph extraction](edges.md), up to three additional people may be linked. People never enter prompt keys, discovery, focus, public reads or the public feed. An accepted role is required to create a person.

**Linking.** In the post's transaction, for each extracted entity in order:

1. Drop it unless its `term` is in the article. A term of 3 characters or fewer must match a whole word.
2. Normalize the key like a tag key. Drop an unknown kind.
3. Clamp the relevance to 0 to 100 and the sentiment to -1 to 1. A missing score stays NULL.
4. Resolve ordinary entities by verified identifier, key, alias and unique compatible term. For people require matching role context and a matching key, alias or numeric sibling.
5. Keep one candidate per resolved entity. The highest relevance wins. A missing relevance beats any score.
6. A disabled entity adds nothing. Otherwise link the post with the winner's scores. Save every candidate's term under the post's language.
7. If nothing resolved, the post is trusted and the relevance is 50 or more or missing, create the entity as `proposed` with its listed tags that are enabled and active.
8. Untrusted posts link to existing entities and never create one. A trusted, grounded relationship can propose a lower-scoring endpoint. Its score stays low.

Entities are locked in key order, so two posts cannot deadlock.

**Scores.** Relevance is an integer 0 to 100 for how much the post is about the entity. Sentiment is a number from -1 to 1 for the post's tone toward it. Both are written once with the link. The insert keeps `ON CONFLICT DO NOTHING`, so they are never rewritten. Kharoborathus uses relevance. Sentiment is stored and exposed for consumers only.

**Relevant links.** A link is relevant when its relevance is 50 or more, or NULL. NULL means no score, and an unscored link still counts. Only relevant links count in:

- Strength, the prompt key order, the admin support count and the search catch-up order.
- Promotion.
- New event searches and focus depth searches, see [search-discovery](search-discovery.md).
- `entities` on a post.
- The `entity` filter of `GET /posts`, by default.

**Promotion.** A proposed entity becomes `active` once 3 relevantly linked posts from enabled, active sources on 2 distinct domains exist within 30 days. It is checked when a post links, so the post that tips it can already trigger a search.

**Strength.** The number of posts relevantly linked in the last 30 days, from any source. It is computed on read and never stored.

**Discovery.** See [search-discovery](search-discovery.md).

- An event's entity must be one of the post's linked entities.
- A trusted post starts an event search only for an active or focused entity that it links relevantly.
- A trusted post linking a focused entity relevantly queues a depth search, linked to that post.
- Turning focus on in the admin also queues one, through `queueFocusDepth`. It links the entity's newest relevantly linked post. An entity without posts gets none until its first trusted post.
- An entity gets at most one depth search per 7 days.
- When searches are held back, event queries go before depth queries. Then focused entities go first, then the strongest.

**Public API.**

- `GET /entities` answers active, enabled entities with `id`, `key`, `name`, `kind`, `terms`, `tags` and `strength`. Status, focus and enabled stay out. It is ordered by strength, then key, and never null.
- Filters are `kind`, `tag`, `category`, `limit` and `offset`. The limits are the posts route's.
- `tags` holds enabled, active tags only. The `tag` and `category` filters count those too.
- `id` is a UUID that never changes, so a merge can point at the target. A `GET /entities/{key}` answer has it too.
- `GET /entities/{key}` answers one entity. An alias key gives its target. An unknown, private, proposed or disabled entity gives 404. Detail adds current [edges](edges.md).
- `GET /posts?entity=<key>` keeps posts linked to the entity. Repeating it needs every entity, like `tag`. At most 10 distinct keys. A proposed, disabled or unknown key gives an empty list.
- `minRelevance` is an integer 0 to 100, default 50. A post matches when its link has that relevance or more, or NULL. A bad value gives 400. It applies to every `entity` filter, and does nothing without one.
- A post carries `entities`, the keys of its enabled, active, relevantly linked entities ordered by key. With a low `minRelevance`, it can leave out the entity it was filtered by.
- A post also carries `fetchedAt` and `source`, see [change-feed](change-feed.md) and [trust-model](trust-model.md). `fetchedAt` is when its content first arrived.

**Admin.**

- `GET /admin/entities` filters by `kind`, `status`, `focus` and `search`, 50 a page. It orders by focus, then strength, then key.
- `search` matches key, name and terms.
- `GET /admin/entities/{key}` adds aliases, trusted support and the entity's last 20 queries. An alias key gives 404.
- `PATCH /admin/entities/{key}` takes any of `enabled`, `focus`, `kind` and `name`. It answers 204, 400 or 404.
- `PUT /admin/entities/{key}/tags` replaces the entity's tags. An unknown tag gives 400.
- `POST /admin/entities/merge` takes `from` and `to`. The same key gives 400, an unknown one 404.
- `GET /admin/posts?entity=<key>` lists the entity's posts, passing mentions too. The admin shows no scores yet.

**Merge.** Merging tag `from` into `to` copies `from`'s entity links to `to` before `from` is deleted.

A merge rejects conflicting identifiers, incompatible endpoints and moves across the person boundary. The transaction transfers identifiers and rebuilds affected [edges](edges.md) alongside the following changes.

- Posts, terms and tags move to `to`, skipping duplicates. A moved link keeps its scores. Where `to` already links the post, its link and scores stay.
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

All of it is in [004_entities.sql](../../internal/migrations/004_entities.sql). [010_relevance.sql](../../internal/migrations/007_relevance.sql) adds `relevance SMALLINT` and `sentiment REAL` to `post_entities`. NULL means no score. That covers links made before 007 and links the old api writes during a deploy. It also covers scores the model leaves out. Depth queries repeat the same text weekly, so the unique index on `discovery_search_queries.query` leaves out `action = 'depth'`. 004 also backfills entities from the ones discovery already recorded.

## Deploy and rollback

The migration drops `UNIQUE (query)` on `discovery_search_queries`. The pre-entities `insertQuery` uses `ON CONFLICT (query)` and fails against the partial index. So event discovery breaks until the new api runs.

- Deploy the api right after the migration. CI migrates before the deploy.
- Prefer a time outside DeepSeek's off-peak enrich window.
- A rollback of the api to a pre-entities image breaks event discovery the same way.
- Before such a rollback, remove the depth rows: `DELETE FROM discovery_search_queries WHERE action = 'depth'`. Or dedupe them. Then restore `UNIQUE (query)`.
- An api rolled back to before 007 moves links in merges without their scores.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Entities per post | 5, `maxEntities` | A few most relevant links beat a long tail. |
| Relevant threshold | 50, `RelevantThreshold` | Where a post begins to be about the entity. |
| `minRelevance` default | 50 | Same as the threshold. |
| Relevance scale | 0 to 100 | RavenPack's scale, see [roadmap](roadmap.md). |
| Sentiment scale | -1 to 1 | Shared by the products in the roadmap. |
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

- Old links have no scores and count as relevant. Backfilling them is undecided.
- How an entity is relevant is roadmap item 8.
