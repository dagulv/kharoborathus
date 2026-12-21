# Relevance and sentiment per entity link

## Intent

A post links up to eight entities, and today every link counts the same. An article about Volvo Cars' Q3 report that names Geely once as the owner counts toward both. Consumers cannot tell a post about a company from a post that names it. Kharoborathus cannot either: entity strength, promotion, searches and the entity feed all count passing mentions.

This design gives each post and entity link two scores, set once when the link is made:

- **Relevance**, 0 to 100: how much the post is about the entity.
- **Sentiment**, -1 to 1: the post's tone toward that entity.

Kharoborathus uses relevance itself. Only links of 50 or more count toward strength, promotion and searches, and the entity feed hides passing mentions by default. Sentiment is stored and exposed for consumers. Kharoborathus does not use it.

Both are general. Neither is about markets.

## Goals

- Every new link carries a relevance and a sentiment from the enrich DeepSeek call.
- Neither score is ever rewritten once the link exists.
- Only relevant links, at 50 or more, count toward strength, promotion, search priority and new searches.
- `GET /posts?entity=` hides passing mentions by default and can show them on request.
- A post's `entities` lists the entities it is about.
- The change feed's link snapshot carries both scores.

## Non-goals

- How an entity is relevant: its role, new connections, conclusions or arguments. That is a later step, noted in [roadmap](../../kb/roadmap.md) item 8.
- Sentiment per event, or per post as a whole.
- Scoring links made before this change. They keep NULL scores.
- Using sentiment anywhere in Kharoborathus.
- Story clustering. Until roadmap step 3, a consumer that adds up sentiment across posts counts one story once per copy.

## Anti-goals

- Sentiment as a tag. The enrich prompt's ban on sentiment and market-direction tags stays.
- Passing mentions creating new entities. A trusted post only creates a proposed entity for a link it is about.
- An entity disappearing from its feed or ranking because its links predate the scores.

## Approaches

- **A. DeepSeek scores both in the enrich call. Picked.** Each extracted entity gains `relevance` and `sentiment`. The model understands meaning, there is no extra call, and the later "how it is relevant" step can extend the same output.
- **B. Position rule.** Relevance from where the entity's term appears: title, opening paragraphs, body or quotes. Deterministic and free, but it misreads meaning, and sentiment still needs DeepSeek.
- **C. Both.** DeepSeek gives a band and position refines it. More precise, but two systems to tune before any data exists.

## Design

### Extraction

The enrich prompt's entity section changes:

- The list may now include entities the article mentions in context, not only ones it is about. Generic words, people and places stay out. The cap drops from eight to five, most relevant first, so a post links its few most relevant entities.
- Each entity gains:
  - `relevance`: an integer 0 to 100 for how much the article is about it. Anchors: 90 to 100 the main subject, 60 to 89 a party to the main event or a central part of it, 20 to 59 discussed as context, 0 to 19 a passing mention.
  - `sentiment`: a number -1 to 1 for the article's tone toward this entity, not the article's tone in general. 0 is neutral or mixed. Positive and negative are judged from the entity's point of view.
- `ExtractedEntity` in `internal/adapter/postgres/entity.go` gains `Relevance *int` and `Sentiment *float64`. Both are required in the tool schema.
- A relevance outside 0 to 100 is clamped. A sentiment outside -1 to 1 is clamped.
- A score the model still leaves out is stored as NULL, like an old link. A missing relevance then counts as relevant, so a model slip never hides a link.

### Storage

Migration `007_relevance.sql`:

```sql
ALTER TABLE post_entities ADD COLUMN relevance SMALLINT;
ALTER TABLE post_entities ADD COLUMN sentiment REAL;
```

- NULL means the link was made before this change.
- Linking writes both in the post_entities insert. The insert keeps `ON CONFLICT DO NOTHING`, so a link never has its scores rewritten.
- Several extracted entities can resolve to one entity, through an alias or a term. The candidate with the highest relevance wins. Its scores go on the link, and its name, kind and tags are used if the entity is created.

### Creating entities

A trusted post creates a proposed entity only for a candidate with relevance 50 or more, judged on the winning candidate per entity. A lower candidate still links to an existing entity.

### Relevant links

A link is relevant when its relevance is 50 or more, or NULL. The NULL rule keeps old links counting.

Only relevant links count in:

- Strength, wherever it is computed: the prompt key order and `ListPublic` in `entity.go`, the admin support count, and the search catch-up order in `internal/adapter/search/store.go`.
- Promotion in `promoteEntity`.
- New searches: an event only creates a search for an entity the post links relevantly. Joining an existing search is unchanged. `domain.LinkedEntity` gains the link's relevance so `Discover` can tell.
- Focus depth searches: `Discover` queues one only for a focused entity the post links relevantly, and `queueFocusDepth` picks the newest relevant post.

### Public API

- `GET /posts?entity=<key>` gains `minRelevance`, an integer 0 to 100, default 50. A post matches when its link to the entity has relevance at or above it, or NULL. A malformed or out-of-range value is a 400.
- `minRelevance` applies to every `entity` filter in the request. Without an `entity` filter it does nothing.
- A post's `entities` lists its relevant links only, ordered by key, as today.
- `GET /entities` strength counts relevant links only.

### Merges

Merging entities moves each link with its scores. The admin's post filter by entity still matches every link, so an admin can see passing mentions. The admin shows no scores yet. Where the target already links the post, the target's link and scores stay, as today.

### Change feed

`post_entity_change` gains `relevance` and `sentiment`, NULL for old links. Migration 007 replaces the function. A link's scores never change, so no `updated` change is needed.

### Docs

`docs/kb/entities.md` covers the scores, the threshold and `minRelevance`. `docs/kb/search-discovery.md` covers the relevance gate on searches. `docs/kb/change-feed.md` lists the two new link fields.

## Calls made without asking

- The prompt now lists entities mentioned in context too, so low scores exist to filter on. Without that, relevance would almost always be high and the threshold would do little.
- Only candidates at 50 or more create new entities, so passing mentions add no noise to the entity list.
- NULL counts as relevant, so nothing changes for links made before the migration.
- `minRelevance` defaults to 50, and a post's `entities` shows relevant links only.
- Relevance is an integer and sentiment a real, matching the roadmap's scales.
- Several candidates resolving to one entity: the highest relevance wins, for scores and for creation.
- A score the model leaves out is NULL and counts as relevant.
- Focus depth searches use the same relevance gate as event searches.
- With `minRelevance` below 50, a post's `entities` can leave out the entity it was filtered by. The feed shows what a post is about; the filter decides which posts appear.
- The admin's post filter and pages are unchanged.

## Left to the builder

- The prompt's exact wording beyond the anchors above.
- Whether "relevant" is a SQL fragment, a view or a constant shared by the queries.
- Test layout. DB tests run on the embedded Postgres.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Relevance scale | 0 to 100 | RavenPack's scale, per the roadmap. |
| Sentiment scale | -1 to 1 | Shared by RavenPack, Event Registry and Bigdata.com. |
| Relevant threshold | 50 | Where "the post is about it" begins on the scale. |
| `minRelevance` default | 50 | Same as the threshold. |
| Entities per post | 5 | Lowered from 8 by the user. `maxEntities` in `entity.go` and the prompt both change. |

## Open questions

- When to backfill scores for old links, if ever.
