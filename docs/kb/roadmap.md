# Roadmap

**Status:** idea
**Related:** [index](index.md), [change-feed](change-feed.md), [post-linking](post-linking.md), [entities](entities.md), [trust-model](trust-model.md)

## Summary

Features to build after the market add-on's build order, ranked by value. Each one is something comparable news products already ship, checked against vendor docs on 2026-11-30. Every feature is general and none narrows Kharoborathus to markets.

## Current state

The add-on build order from the 2026-11-26 project review:

| Step | What | Today |
| --- | --- | --- |
| 1 | Change feed, `fetchedAt`, source trust and origin, entity UUID | Built, see [change-feed](change-feed.md). |
| 2 | Latency for urgent posts | Designed in `2026-12-02-urgent-enrich-design.md`. |
| 3 | Relevance and sentiment per entity link | Not started. |
| 4 | Listed companies with identifiers | Not started. Needs a data source. |
| 5 | Post links and events in the API and feed | Designed in [post-linking](post-linking.md). Nothing writes links. |
| 6 | Multi-year history | Not started. Depth target open. |

The features below extend that order. Items 1 to 3 change how steps 3 to 5 should be built.

## Design

### Priority 1: shape the steps already planned

1. **Relevance and sentiment per link, set the way the leaders do.** RavenPack scores relevance 0 to 100 from where an entity appears: headline 100, first paragraphs 80 to 89, a quoted source 10. LSEG uses 0 to 1 per asset. Both store sentiment per entity and per event, from -1 to 1, never per article. Enrich already extracts entities and events, so the same call can return both fields.
2. **Keep near duplicates as links, do not drop them.** Event Registry flags duplicates, Perigon keeps reprint groups, Feedly and Google News show one item with "N sources". Step 1 drops duplicates today, which throws away the source count clustering needs. A duplicate should become a `duplicate_of` link to its first post and skip enrich.
3. **Story clustering with a source count.** Ground News, Particle, Google, Kagi, Techmeme, Event Registry and Perigon all group articles into stories. Build `same_event` from [post-linking](post-linking.md) on top of item 2. Expose the story's post count and distinct source count.
4. **Identifiers with validity ranges.** RavenPack maps one permanent entity id to ISIN, ticker and exchange, each valid from a date to a date. Point-in-time lookups then stay correct after a ticker change. Store identifiers this way in step 4.
5. **Wikidata ids on entities.** Event Registry, Perigon and Diffbot link entities to Wikidata, Wikipedia or DBpedia. It disambiguates entities that are not listed companies, which step 4 does not cover, and it is cheaper.

### Priority 2: new fields on what is stored

6. **Novelty.** RavenPack stores the days since the last similar event. LSEG counts similar items over 12 hours to 7 days and links to the earlier ones. With simhash and stored events, novelty per entity and event is one query at enrich time.
7. **Content type and source rank.** RavenPack tags each item as flash, full article, press release or table, and ranks sources 1 to 10. Perigon stores source rank and paywall. Today a source is only trusted or not. Add a content type per post and a rank per source.
8. **Press releases as sources.** Newsfilter, Benzinga, Inderes and Feedly Market Intelligence ingest press releases and filings next to news. MFN is the first candidate for the Nordic market.
9. **Fact, forecast or opinion per event.** RavenPack tags every event this way. It is the "claim certainty" item from the review, and enrich can return it.

### Priority 3: delivery and the public app

10. **Push on top of the change feed.** Benzinga, Perigon, LSEG and Dataminr push through WebSocket or webhooks. The change feed design leaves this out, and a stream can read the same `changes` table.
11. **Urgency as a level.** LSEG, Benzinga and Dataminr expose urgency or importance on each item. The urgent enrich design keeps the score internal. Expose it once a consumer asks.
12. **RSS out per tag, entity or search.** Inoreader, Kagi and Techmeme publish feeds. It is cheap and needs no accounts.
13. **Story timeline and entity pages.** Google Full Coverage and Kagi show a timeline per story. Particle has entity pages. Both read data that items 3 and 6 produce.

### Out of scope

- Reader accounts, follows, watchlists, mute rules and alerts. Nearly every reader product has them, but they belong to a product on top of Kharoborathus.
- Price reaction after each item, as in Benzinga NewsQuantified. It belongs in the market add-on.
- Bias and ownership ratings, as in Ground News. Business news has little use for a left-right scale.

### Advantage to keep

Swedish coverage is weak across these products. LSEG covers English and Japanese. Event Registry scores sentiment only in English. Nordic sv and en news with per-entity fields is open ground.

## Schema changes

None yet. Each item gets its own spec.

## Defaults

| Parameter | Value | Why |
| --- | --- | --- |
| Relevance scale | 0 to 100 | RavenPack's scale, fine enough to rank by position. |
| Sentiment scale | -1 to 1 | Shared by RavenPack, Event Registry and Bloomberg. |

## Open questions

- Whether items 2 and 3 should come before step 3, since clustering changes what a post is.
- Source for identifiers: GLEIF, exchange lists or MFN.
- Whether source rank is set by hand, learned from gate pass rates, or both.
- Whether the public app should get RSS out before story pages.
