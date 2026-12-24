# Step 1 graph extraction evaluation

**Keep extraction off.** The paired DeepSeek run failed the release check. After changes to validation, replay retained only 5 of 18 labeled facts. Those five matched, but tuning and scoring used the same articles. The revised prompt still needs independent validation.

## Sample and isolation

With explicit approval, we made 40 calls to deepseek-flash at temperature 0.2. Each article went through ordinary enrichment and graph enrichment once, without prior hints, entity lists or tags. The ordinary prompt has no relationship output. It provides the cost and latency baseline.

We selected 20 articles spanning roughly 20 companies from a local collection of 521 posts and 158 companies on schema 004. The source was read-only and remained on 004. Each prediction was tested as a trusted post in an isolated PostgreSQL transaction that rolled back. No live articles or responses are committed.

The articles span July 2008 through November 2026. Fifteen are Swedish financial articles and five are English, mostly engineering and announcement controls. We used body language to correct a misleading locale. This purposive sample overrepresents Swedish deals, ownership and appointments. It cannot establish performance across languages, all 13 types, repeated identities or large boards.

We labeled 18 relationships before inference. Matching consumes each label once. It compares normalized endpoints, type, statement, qualifier, dates with precision and properties. Quote provenance is checked separately. Validation can remove extraneous properties, so accepted matches can exceed raw exact matches.

## Outcomes

| Stage | Exact precision | Recall | Projected edges | Detected privacy leaks |
|---|---:|---:|---:|---:|
| Raw graph answer | 4/35 | 4/18 | — | — |
| Original live validation | 4/11 | 4/18 | 11 | 0 |
| Final offline replay of the same answers | 5/5 | 5/18 | 5 | 0 |

- The initial run dropped 9 quotes and 15 other validation or resolution failures. It flagged 2 identity mismatches, 2 property mismatches and 0 explicit date mismatches. Other misses included incorrect relationship types and statements. Buying assets was interpreted as buying the seller. A planned divestment prematurely ended ownership. Co-hosting a contest and announcing a merger produced unsupported partnerships.
- The initial support check flagged 4 of 15 fields. Both false end statements generated an end date and precision from publication time. The evaluator now recognizes legitimate derived dates. That correction alone cannot establish that an exit happened.
- Replay dropped 9 quotes and 21 other validation or resolution failures. There were no separate type, endpoint or cap drops. All 5 projected fields had support and there were no detected identity, property or date mismatches among accepted claims. The rejection buckets are inferred from the answer and surviving assertions. They do not distinguish every validation rule.
- Missing entities, altered Markdown, unsupported stages and incomplete sentences reduced recall. Conservative English and Swedish checks reject ambiguous evidence. Neither cap overflowed on real articles. The synthetic replay retains 5 of 6 facts and demonstrates loss of the fourth person in a board list. It also exercises the eight-relation limit and denial handling.

## Resource use

| Prompt | Input tokens | Cache reads | Output tokens | Median call | Sum of calls | Peak estimate |
|---|---:|---:|---:|---:|---:|---:|
| Ordinary | 21,791 | 31,616 | 10,715 | 2,083 ms | 41.712 s | $0.028888 |
| Graph | 22,079 | 46,208 | 15,194 | 2,551.5 ms | 51.989 s | $0.038728 |

Estimated cost rose 34%. The combined $0.067616 uses the repository's peak rates and excludes unreported cache writes. Actual billing may differ. Concurrent calls took about 33 seconds overall.

## Reproduction and follow-up

SHA-256 fingerprints identify the inputs and system prompts.

| Input | SHA-256 |
|---|---|
| Private labeled sample | `d050ade056b19b53ce3cd5b7d3e8c0d1ea0b16764623c3652c7c06dc510b5371` |
| Ordinary | `60b296dbd3fb4ff26f5a228c7bd8216932d85d03680fdaf8df0da5629e424d93` |
| Graph as evaluated live | `f8c4ecb6ed8916446a9a30660a50ec78e3d5f3259a03752f5b9492e9c81d1120` |
| Revised graph, no live run | `4e95626258f3714a4484335a990b9ba20a4164d752f2fa1cd01bce20dfa2549a` |

Run synthetic replay without a model key.

```sh
go test ./internal/core/service/enrich -run '^TestGraphEvaluationReplay$' -v -count=1
```

For stored responses, set GRAPH_EVAL_REPLAY to a private JSON array like [the fixture](../../../internal/core/service/enrich/testdata/graph.json). Set each sample's Replay to the saved Prediction using Index.

Only with fresh authorization for paid calls and article disclosure, configure the model key and use a private input array with Lang, Title, Content, Published (RFC3339) and Gold. Choose a new output file.

```sh
GRAPH_EVAL_LIVE=1 GRAPH_EVAL_INPUT=/private/sample.json GRAPH_EVAL_OUTPUT=/private/fresh.jsonl \
  go test ./internal/core/service/enrich -run '^TestGraphEvaluationLive$' -v -count=1 -timeout=60m
```

Before activation, test the revised prompt on independent labels spanning all types, both languages, ambiguous identities across posts, long board lists, denials, corrections, boilerplate and historical imports. Review missed facts and unsupported interpretations manually. Block rollout on any privacy leak, unsupported projected value or replay discrepancy. Keep withdrawal and visibility safeguards active. Do not start a backfill.

## Local verification

The full Go suite and go vet passed. PostgreSQL, search and enrichment passed under the race detector. The admin Svelte check reported zero errors and warnings, with a separate config.alias deprecation notice. The committed Go tree also compiled independently of local module edits.

Embedded PostgreSQL tests covered a fresh schema and an upgrade from 011. [Lifecycle replay](../../../internal/adapter/postgres/edge_test.go) reproduced the stored public graph through publication, retries, corroboration, merge, hide, restore and correction. Reconciliation produced no additional changes after each checked state. The live sample's privacy check covered private references in the change feed and the entity list returned for discovery. These checks do not prove that article prose is free of names.
