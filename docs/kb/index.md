# Knowledge base

Design notes for Kharoborathus, checked against the code. New pages start from [_template.md](_template.md).

## Goal

Grow beyond hand-picked sources without losing quality. Scale slowly and prefer quality over volume. Tags and entities decide what is relevant.

## Pages

| Page | Status | Description |
| --- | --- | --- |
| [Architecture](architecture.md) | done | Workers, the core and adapter layout, and the source pipeline. |
| [Trust model](trust-model.md) | done | A source is trusted when enabled and active. What trusted posts may do. |
| [Quality gate](quality-gate.md) | done | Step 1 asks Jev whether each raw post is an article, after the near-duplicate check. |
| [Extraction](extraction.md) | done | One LLM-generated CSS rule per domain and field, and a listing's next page. |
| [Backfill](backfill.md) | done | A source's history through its adapter's strategies, on creation, approval or a button. |
| [Enrich](enrich.md) | done | Step 2, off peak: summary, tags, entities and discovery for accepted raw posts. |
| [Categories](categories.md) | done | Groups of tags for browsing and for Jev's first pass. |
| [Entities](entities.md) | done | Specific topics posts are about: extraction, promotion, focus, merge and the public API. |
| [Graph edges](edges.md) | gated | Versioned relationship claims, private people and field-level evidence. |
| [Equity-case research](case-research.md) | gated | Private on-demand research, competing evidence, paths and gaps for a company case. |
| [Change feed](change-feed.md) | done | Every write as an ordered change with a snapshot, served at `GET /changes`. |
| [Events](events.md) | done | Posts about one entity and action in a window, and duplicates that keep their original. |
| [Search discovery](search-discovery.md) | done | Brave searches for events in trusted posts, filtered by Jev, within a daily budget. |
| [Link extraction](link-extraction.md) | done | Trusted posts queue their outbound links in `discovery_posts` inside `Discover`. |
| [Discovered ingest](discovered-ingest.md) | done | Queued links become raw posts through step 1, with a 7-day date window. |
| [Request logs](request-logs.md) | done | Every third-party request and pipeline step as a row in `logs`. |
| [Infra](infra.md) | done | One UpCloud VPS with OpenTofu, cloud-init and Haloy. The admin on bunny.net. |
| [Tag lifecycle](tag-lifecycle.md) | in progress | Proposal, promotion and manual merges are built. Gate, broadness and dormancy are not. |
| [Source lifecycle](source-lifecycle.md) | in progress | Proposed, active and flagged. Promotion and dormancy are not built. |
| [Rollout](rollout.md) | in progress | The six phases and which of them run today. |
| [Post linking](post-linking.md) | designed | Relations between posts. Nothing writes them yet. Events and duplicates are in [Events](events.md). |
| [Classifier gate](classifier-gate.md) | designed | A shadow gate that flags drifting sources. Not built. |
| [Roadmap](roadmap.md) | idea | The add-on build order, what story clustering means, and later features ranked against comparable news products. |

## Flow

1. Trusted sources produce raw posts. Step 1 marks near duplicates and drops non-articles.
2. Enrich turns accepted raw posts into posts with a summary, tags and entities.
3. Trusted posts propose tags and entities, and queue outbound links and event searches.
4. Search hits Jev keeps and outbound links enter `discovery_posts`.
5. Discovered ingest fetches them through step 1 and enrich. New domains become proposed sources.
6. You review proposed sources. An approved source joins step 1.
