# Quality gate

**Status:** done
**Related:** [enrich](enrich.md), [classifier-gate](classifier-gate.md), [discovered-ingest](discovered-ingest.md), [trust-model](trust-model.md), [architecture](architecture.md)

## Summary

Before enrichment, Jev evaluates whether a document contains substantial analysis, significant news or a material announcement from a verified primary source. A personal anecdote can be a genuine article and still be rejected.

## Current state

- [quality.go](../../internal/core/service/source/quality.go): `checkQuality` runs the near-duplicate check, then applies the [editorial policy](../../internal/core/service/source/editorial.go).
- [worker.go](../../internal/core/service/article/worker.go) handles both first attempts and retries for every input.
- [article_work.go](../../internal/adapter/postgres/article_work.go) handles claims, retries and final quality decisions.

## Design

The [article lifecycle](architecture.md) records the current revision’s progress separately from the visible post.

**Flow**

1. Step 1 claims a raw post as `pending`, then fetches, extracts and saves its content as `extracted`. This immediately makes it eligible for evaluation.
2. A match against an accepted or published representative from the last seven days sets `duplicate`.
3. A resync with override accepts the post without asking Jev. Only a rejected post can be resynced this way.
4. Without a Jev key the check is off. Sourced posts pass after duplicate checks. Discovered articles awaiting classification wait for Jev to return. New discovered ingest and search discovery are off.
5. Otherwise Jev receives fourteen questions in one request covering the title and first 60,000 characters of Markdown. The request includes approximate word and paragraph counts, Markdown table detection, DOI mentions, external PDF links, and counts of distinct outbound links and hosts using the [discovery filters](link-extraction.md).
6. The article score must reach 0.80 and at least one path below must pass. Otherwise the worker sets `rejected`.
7. Enrichment claims accepted rows directly from PostgreSQL.

### Editorial policy v6

| Path | Minimum scores |
|---|---|
| Analysis | Depth ≥ 0.75, information gain ≥ 0.75, and either evidence ≥ 0.70 or originality ≥ 0.80 |
| Analysis via strong reasoning | Depth ≥ 0.90, information gain ≥ 0.80, evidence ≥ 0.55 and originality ≥ 0.70 |
| Analytical synthesis | Depth ≥ 0.85, causal reasoning ≥ 0.70, consequence analysis ≥ 0.80, information gain, originality and references each ≥ 0.55 and evidence ≥ 0.30 |
| News | Event significance ≥ 0.80, information gain ≥ 0.70 and evidence ≥ 0.65 |
| Primary | Verified feed and material information ≥ 0.75 |

For analytical synthesis the reference minimum drops to 0.50 when depth reaches 0.90 and originality reaches 0.70. These are the depth and originality thresholds for strong reasoning.

The standard and strong reasoning paths also require at least 0.75 on causal reasoning, consequence analysis or decision relevance. News requires at least 0.75 on consequence analysis or decision relevance. A mechanism can explain a historical trend. News must explain what changes for someone or establish a specific basis for revising a decision or expectation. Counts of past losses alone fall short.

The primary path is limited to direct articles from the active Riksbank press release and ECB press feeds in `primaryFeeds`. The article's HTTPS host must match, ignoring a leading www. Discovered links and other enabled sources may still qualify through analysis or news.

References measure meaningful use of sources and are required for the analytical synthesis path. The two new scores, `transferable_insight` and `analytical_synthesis`, are diagnostic. Only the thresholds above determine acceptance. Links alone cannot qualify a post, and original work can pass without links. A strong urgency score cannot rescue weak content.

The admin quality step records the policy version, structural signals, verified feed status, scores and first matching path. The rejection reason lists unmet requirements. The legacy `score` and `threshold` fields refer to the article question only. Changes affect subsequent evaluations. Existing decisions remain until resync or explicit review.

### Reviewing published posts

Run `kharoborathus review <published-through RFC3339> <batch-size> <extra-daily-jev-calls>` with a fixed publication cutoff. Use zero extra calls unless an operator approves a temporary allowance. This raises the daily call ceiling only for the review process. Repeating the same allowance on the same UTC day keeps the same ceiling. The normal spend cap, pause switch and zero limits still apply.

Version 6 reuses version 5 scores for the same URL, revision, title and body because the questions are identical. The trace records the original score version.

The command includes previously rejected publications and skips completed reviews of this policy version. It scores the stored article body, preferring a newer extracted revision with nonempty Markdown. It saves the reviewed title and body with the decision and preserves existing summaries and tags. A provider failure stops the batch for retry. The review stays with the published revision. A rejection hides the post from public reads while retaining admin history. A newly published replacement clears the old review.

### Calibration

Use a labeled JSON array with `title`, `url`, `accept` (boolean), and either `content` (Markdown) or `html` for each example. Set `primary` only for examples independently verified as direct primary releases. The calibration test uses this label in place of a database lookup.

```sh
JEV_QUALITY_SAMPLE=/absolute/path/sample.json go test ./internal/core/service/source -run '^TestQualityCalibration$' -count=1 -v
```

This opt-in test sends each example to Jev with the development key and incurs one metered request per example outside the production budget. It prints per-example scores, false accepts and false rejects, alongside errors from using the article dimension alone on the same response. It fails on any mismatch. Review a separate sample across publishers, languages and paths before rollout. The three examples used to tune the criteria are regression cases and cannot estimate overall error rates.

For ten longer articles from Ekonomistas and Investerarfysikern, generate the labeled file from the repository root with the command below. It downloads public WordPress content without calling Jev. Pass the file to the calibration test above. The optional `wantPath` field requires each article to qualify as `analysis`, so even acceptance through another path fails this check.

```sh
python3 internal/core/service/source/testdata/long_analysis.py > /tmp/long-analysis.json
```

The initial v2 run accepted seven of ten. The AI policy, global debt crisis and US earnings articles missed the criteria. The v3 strong reasoning rule admits the US earnings example while preserving minimum scores on all four dimensions. The v4 run retained those eight and missed the same AI and debt articles on information gain and support. All ten passed the v5 calibration. All ten remain positive examples so future calibration can measure these misses. The offline decision tests freeze the passing scores and run without network access to Jev.

**Urgency**

1. The same Jev request carries the `urgent` question. It runs on the same title and markdown.
2. The instructions read: "Is this news a reader would need within the hour: a new event, decision, result or announcement, published while it is still unfolding?"
3. True means "A fresh report of something that just happened or was just announced."
4. False means "Analysis, opinion, background, guides, features, or coverage of something days old."
5. The score is saved as `raw_posts.urgency`, in the same write as the status. A rejected post keeps its score too.
6. Urgency affects scheduling only.
7. The score stays NULL when the check did not run. That covers no Jev key, a manual override and a duplicate.
8. The score is also in the `quality_check` step output as `urgency`. Enrich reads it, see [enrich](enrich.md).
9. A resync clears the score with `Reclaim`, then the check sets it again.
10. Jev fails the whole request when any answer is missing. So a missing urgency answer is an error and leaves the article `extracted` for retry.

**Retry**

1. Workers claim due `extracted` rows in order of eligibility.
2. During a provider outage each affected worker pauses for one minute. Outages do not consume the article's retry budget.
3. Individual failures delay only that article. The delay doubles from one minute up to 64 minutes. Ten counted failures stop the revision.
4. An accepted article that exhausts enrichment retries or completes a resync releases its copies for evaluation.

Duplicates:

- The status stays next to `duplicate_of`. Workers and the admin filter read the status, and a duplicate needs a final state that is neither accepted nor rejected.
- `duplicate_of` can be empty while the status is `duplicate`. That covers rows from before events, and rows whose original was deleted.
- No constraint ties the two. Resync clears the pointer when it returns a duplicate to `pending`.
- A duplicate is never enriched and never becomes a post. It is served with the post its original became.
- `FinishQuality` writes the status, the urgency and the pointer together.
- The `duplicate_check` step output carries `duplicateOf`.

Rules:

- An error never counts as a quality rejection.
- Each outcome is a trace step, `duplicate_check` and `quality_check`, with the score and threshold.
- Only accepted revisions proceed to enrichment.

## Schema changes

`raw_posts.status` and `raw_posts.simhash` are in [001_init.sql](../../internal/migrations/001_init.sql). [002_post_trace.sql](../../internal/migrations/002_post_trace.sql) adds the `missing` status and lets `raw_posts.content` be NULL until the fetch. [006_urgency.sql](../../internal/migrations/006_urgency.sql) adds `raw_posts.urgency`. [008_events.sql](../../internal/migrations/008_events.sql) adds `raw_posts.duplicate_of`. `posts` has no status column.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Article threshold | 0.8 | `articleThreshold`, same as the tag threshold. |
| Urgency threshold | 0.8 | `urgencyThreshold` in enrich, see [enrich](enrich.md). |
| Article text | 60,000 characters | `maxArticleState`. |
| Duplicate window | 7 days | `duplicateWindowDays`. |
| Duplicate distance | 3 bits | `maxDuplicateDistance`. |
| Attempt lease | 10 minutes | Another worker can recover interrupted work. |

## Open questions

- Whether a source's rejection rate should set `flagged`. Nothing sets it today, see [classifier-gate](classifier-gate.md).
