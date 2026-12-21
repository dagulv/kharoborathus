# Roadmap

**Status:** idea
**Related:** [index](index.md), [events](events.md), [change-feed](change-feed.md), [post-linking](post-linking.md), [entities](entities.md), [trust-model](trust-model.md)

## Summary

The market add-on's build order and the features to build after it, ranked by value. Each feature is something comparable news products already ship, checked against vendor docs on 2026-11-30. Every feature is general and none narrows Kharoborathus to markets.

## Current state

The add-on build order. It started in the 2026-11-26 project review. Duplicate linking and clustering moved to step 3 on 2026-12-02. Step 4 was built before it. Step 3 is built too.

| Step | What | Today |
| --- | --- | --- |
| 1 | Change feed, `fetchedAt`, source trust and origin, entity UUID | Built in PR 9, see [change-feed](change-feed.md). |
| 2 | Latency for urgent posts | Built in PR 10, see `2026-12-02-urgent-enrich-design.md`. |
| 3 | Copies and events | Built, see [events](events.md). Duplicates keep `duplicate_of`. |
| 4 | Relevance and sentiment per entity link | Built, see [entities](entities.md). Kharoborathus uses relevance too. |
| 5 | Listed companies with identifiers | Not started. Needs a data source. |
| 6 | Discovered links and event mentions in the API and feed | Not started. Event mentions are stored per search query. |
| 7 | Multi-year history | Not started. Depth target open. |

Step 3 is built as events and duplicates, not as `discovery_related_posts` links. Step 3 keeps the source count and first report that dropping duplicates loses, and gives novelty, event pages and timelines a group to read. It uses step 4's relevance, so a passing mention never puts a post in an event.

## Design

### What clustering means

The events spec names a story an **event**, and the per-post events from enrich **event mentions**.

A story is one real-world happening, such as Volvo Cars publishing its Q3 report. Many articles report it. Clustering groups those articles into one story, so a reader or a consumer sees the happening once with every article under it.

Two levels of sameness feed it:

- **Duplicate.** The same text published twice: a wire item republished by several sites, or a press release copied with small edits. Simhash finds it, at 3 bits or fewer apart within 7 days. A duplicate adds a source but no new content.
- **Same story.** Different text about the same happening. A press release, a Reuters item and a Dagens industri analysis of the Q3 report share no text. They share an entity and an event action, such as Volvo Cars and `reports_earnings`, within a short window. This is the `same_event` relation in [post-linking](post-linking.md).

What a story gives:

- One id per story, anchored on its earliest post.
- Every post in it, with its relation to the anchor: `duplicate_of` or `same_event`.
- A post count and a distinct source count. Many independent sources on one story signal weight. Many copies from one wire do not.
- The first report: which source had it first, and when, from `fetchedAt`.

Comparable products show it as one item with "N sources": Google Full Coverage, Ground News, Particle and Techmeme. Event Registry and Perigon put a story id on every article in their APIs.

Step 3 builds it in two parts:

1. **Keep duplicates as links.** Step 1 marks a duplicate and drops it today. It should instead link the duplicate to its first post with `duplicate_of` and skip enrich, since the first post already holds the summary, tags and entities.
2. **Link same-story posts.** At enrich, a post whose entity and event action match a post from the last few days gets a `same_event` link to the earliest one. The story id and counts follow from the links, and both kinds of link go into the change feed.

### Priority 1: shape the steps already planned

1. **Relevance and sentiment per link, set the way the leaders do.** This is step 4. RavenPack scores relevance 0 to 100 from where an entity appears: headline 100, first paragraphs 80 to 89, a quoted source 10. LSEG uses 0 to 1 per asset. Both store sentiment per entity and per event, from -1 to 1, never per article. Enrich already extracts entities and events, so the same call can return both fields.
2. **Identifiers with validity ranges.** This is step 5. RavenPack maps one permanent entity id to ISIN, ticker and exchange, each valid from a date to a date. Point-in-time lookups then stay correct after a ticker change.
3. **Wikidata ids on entities.** Event Registry, Perigon and Diffbot link entities to Wikidata, Wikipedia or DBpedia. It disambiguates entities that are not listed companies, which step 5 does not cover, and it is cheaper. Better entity matching also makes `same_event` links more accurate.

### Priority 2: new fields on what is stored

4. **Novelty.** RavenPack stores the days since the last similar event. LSEG counts similar items over 12 hours to 7 days and links to the earlier ones. With stories from step 3, novelty is the time since the entity's previous story with the same action.
5. **Content type and source rank.** RavenPack tags each item as flash, full article, press release or table, and ranks sources 1 to 10. Perigon stores source rank and paywall. Today a source is only trusted or not. Add a content type per post and a rank per source.
6. **Press releases as sources.** Newsfilter, Benzinga, Inderes and Feedly Market Intelligence ingest press releases and filings next to news. MFN is the first candidate for the Nordic market. A press release is often the first post of a story.
7. **Fact, forecast or opinion per event.** RavenPack tags every event this way. It is the "claim certainty" item from the review, and enrich can return it.
8. **How an entity is relevant.** Step 4 scores how relevant an entity is to a post. A later step says how it is relevant, with the post as evidence:
   - Its role in the post: the subject, a party to a deal, a competitor, a supplier, a customer, or a passing mention.
   - New connections it reveals to similar companies, industries or markets. These feed the entity relations in the market add-on's graph.
   - Conclusions or arguments the post makes about the entity.
   - What the post implies for current or different workflows and processes, for a consumer or for Kharoborathus itself.

   Enrich already reads the post with its entities, so the same call could return a role and short claims per link.

### Priority 3: delivery and the public app

9. **Push on top of the change feed.** Benzinga, Perigon, LSEG and Dataminr push through WebSocket or webhooks. The change feed design leaves this out, and a stream can read the same `changes` table.
10. **Urgency as a level.** LSEG, Benzinga and Dataminr expose urgency or importance on each item. The urgent enrich design keeps the score internal. Expose it once a consumer asks.
11. **RSS out per tag, entity or search.** Inoreader, Kagi and Techmeme publish feeds. It is cheap and needs no accounts.
12. **Story pages and entity pages.** Google Full Coverage and Kagi show each story with its timeline. Particle has entity pages. Both read the stories from step 3.

### Out of scope

- Reader accounts, follows, watchlists, mute rules and alerts. Nearly every reader product has them, but they belong to a product on top of Kharoborathus.
- Price reaction after each item, as in Benzinga NewsQuantified. It belongs in the market add-on.
- Bias and ownership ratings, as in Ground News. Business news has little use for a left-right scale.

### Advantage to keep

Swedish coverage is weak across these products. LSEG covers English and Japanese. Event Registry scores sentiment only in English. Nordic sv and en news with per-entity fields is open ground.

## Schema changes

None yet. Each step gets its own spec. Step 3 writes the existing `discovery_related_posts` table.

## Defaults

| Parameter | Value | Why |
| --- | --- | --- |
| Duplicate distance | 3 of 64 bits | `maxDuplicateDistance` today. |
| Duplicate window | 7 days | `duplicateWindowDays` today. |
| Relevance scale | 0 to 100 | RavenPack's scale, fine enough to rank by position. |
| Sentiment scale | -1 to 1 | Shared by RavenPack, Event Registry and Bigdata.com. |

## Open questions

- A duplicate stays a raw post and never becomes a post. Should `duplicate_of` link a raw post to a post, or should a duplicate become a post that borrows its first post's enrich?
- How long a same-story window is: a day, or the 7 days duplicates use.
- Whether a story needs an entity and an action to match, or also a minimum text similarity.
- Source for identifiers: GLEIF, exchange lists or MFN.
- Whether source rank is set by hand, learned from gate pass rates, or both.
- Whether the public app should get RSS out before story pages.
