# Relevance and Sentiment Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every new post and entity link carries a relevance (0 to 100) and a sentiment (-1 to 1) from the enrich DeepSeek call, never rewritten, and Kharoborathus counts only relevant links.

**Architecture:**
- **Store.** Migration 007 adds the two columns to `post_entities` and the scores to the link snapshot. Linking writes them once.
- **Counting.** One SQL fragment defines a relevant link, used by strength, promotion, focus depth and the search order.
- **Discover and API.** Searches start only for relevant links. `GET /posts?entity=` filters by `minRelevance`, and a post's `entities` lists relevant links.
- **Prompt.** Enrich asks for up to five entities, context mentions included, each with relevance and sentiment.

**Tech Stack:** Go, pgx v5, tern migrations, Postgres 18, DeepSeek tool calls with a JSON schema from struct tags.

**Spec:** `docs/superpowers/specs/2026-12-04-relevance-sentiment-design.md`

## Global Constraints

- **Branch** `claude/relevance`, stacked on `claude/latency` (PR #10). Migrations 001 to 006 are never edited. The new file is `internal/migrations/007_relevance.sql`. No `{{` in SQL.
- **Scales.** Relevance `SMALLINT` 0 to 100, clamped. Sentiment `REAL` -1 to 1, clamped. NULL means no score.
- **Relevant** means `relevance IS NULL OR relevance >= 50`. The threshold is `domain.RelevantThreshold = 50`.
- **Entities per post** `5`: `maxEntities` in `internal/adapter/postgres/entity.go` and the prompt.
- **Never rewritten.** The link insert keeps `ON CONFLICT DO NOTHING`.
- **Creation.** A trusted post creates a proposed entity only when the winning candidate's relevance is 50 or more. The winner per entity is the candidate with the highest relevance; it supplies scores, name, kind and tags.
- **Unchanged.** The admin's post filter by entity matches every link. The enrich ban on sentiment tags stays.
- **DB tests** run on the embedded Postgres: `env -u TEST_POSTGRES_CONN go test ...`. Never read `.env`.
- **Go style** per `~/.claude/CLAUDE.md`. `gofmt -l ./internal ./cmd` prints nothing.
- **Commits.** One purpose per commit. Never push.

## Review Focus

- **Two candidates for one entity**, relevance 30 and 80: the link gets 80 and that candidate's sentiment; the entity is created from the 80 candidate. Task 1.
- **A link with NULL relevance** still counts toward strength and promotion and shows in the entity feed. Task 2 and Task 4.
- **A focused entity mentioned in passing** gets no depth search. Task 3.
- **`minRelevance=abc` or `101`** answers 400. Task 4.
- **A merge where the target already links the post** keeps the target's scores. Task 1.

---

### Task 1: Store scores on links

**Files:**
- Create: `internal/migrations/007_relevance.sql`
- Modify: `internal/adapter/postgres/entity.go`, `internal/core/domain/entity.go`
- Test: `internal/adapter/postgres/entity_test.go`, `internal/adapter/postgres/change_test.go`, `internal/migrations/migrations_test.go`

**Interfaces:**
- Produces, SQL: `post_entities.relevance SMALLINT`, `post_entities.sentiment REAL`; `post_entity_change` replaced with `relevance` and `sentiment` added.
- Produces, Go: `ExtractedEntity.Relevance *int \`json:"relevance"\``, `ExtractedEntity.Sentiment *float64 \`json:"sentiment"\`` (no `omitempty`, so the tool schema requires them); `domain.LinkedEntity.Relevance *int \`json:"relevance"\``; `domain.RelevantThreshold = 50`; `maxEntities = 5`.
- `LinkEntities` writes the winning candidate's clamped scores in the link insert, gates creation on relevance, and fills `LinkedEntity.Relevance`.
- `MergeEntities` copies `relevance` and `sentiment` with each moved link.

- [ ] **Step 1: Write the failing tests.**
  - `TestLinkScores`: an extracted entity with relevance 80 and sentiment -0.4 gives a link with exactly those values, and `LinkedEntity.Relevance` 80.
  - `TestLinkScoresClamped`: relevance 140 and sentiment -3 store 100 and -1.
  - `TestLinkScoresMissing`: nil relevance and sentiment store NULL.
  - `TestLinkScoresHighestCandidateWins`: two candidates resolving to one entity, relevance 30 then 80 with different sentiments, link with 80 and the second sentiment.
  - `TestLinkCreatesOnlyRelevant`: a trusted post with a new entity at relevance 40 creates nothing; at 60 creates it, with the 60 candidate's name and kind.
  - `TestLinkScoresNeverRewritten`: linking the same pair again with other scores keeps the first.
  - `TestLinkCapFive`: six extracted entities link at most five.
  - `TestMergeCarriesScores`: a moved link keeps its scores; where the target already links the post, the target's scores stay.
  - `TestSnapshots` in change_test.go: the post_entity snapshot has `relevance` and `sentiment` keys.
  - `TestFilesListsMigrations`: lists `007_relevance.sql`.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/adapter/postgres/ ./internal/migrations/ -run 'LinkScores|LinkCreatesOnlyRelevant|LinkCapFive|MergeCarriesScores|TestSnapshots$|FilesListsMigrations' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the same command, then the full suite.** Expected: PASS.
- [ ] **Step 5: Commit** `Store relevance and sentiment on entity links`.

### Task 2: Count only relevant links

**Files:**
- Modify: `internal/adapter/postgres/entity.go`, `internal/adapter/search/store.go`
- Test: `internal/adapter/postgres/entity_test.go`, `internal/adapter/search/search_test.go`

**Interfaces:**
- Consumes: Task 1's columns and `domain.RelevantThreshold`.
- Produces: one SQL fragment for a relevant link, used wherever `post_entities` is counted for strength, promotion, admin support, focus depth's newest post and the search catch-up order.

- [ ] **Step 1: Write the failing tests.**
  - `TestStrengthCountsRelevant`: an entity with links at 90, NULL and 20 has strength 2 in `ListPublic` and in the admin list.
  - `TestPromoteCountsRelevant`: three trusted posts on two domains at relevance 20 do not promote; at 60 they do; with NULL they do.
  - `TestSupportCountsRelevant`: the admin entity's support skips a link at 20.
  - `TestFocusDepthUsesRelevantPost`: `queueFocusDepth` picks the newest post whose link is relevant, skipping a newer one at 10.
  - `TestPromptKeysOrderRelevant`: an entity with two links at 10 ranks below one with one link at 80.
  - `TestCatchUpOrderRelevant` in search_test.go: in the catch-up order of `internal/adapter/search/store.go`, a pending event query whose entity has two links at 10 ranks below one whose entity has one link at 80, all else equal.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/adapter/postgres/ ./internal/adapter/search/ -run 'CountsRelevant|FocusDepthUsesRelevantPost|PromptKeysOrderRelevant|CatchUpOrderRelevant' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the same command, then the full suite.** Expected: PASS.
- [ ] **Step 5: Commit** `Count only relevant entity links`.

### Task 3: Search only for relevant links

**Files:**
- Modify: `internal/adapter/search/discover.go`
- Test: `internal/adapter/search/discover_test.go`

**Interfaces:**
- Consumes: `domain.LinkedEntity.Relevance` from Task 1.
- An event creates a new search only when its matched entity's link is relevant. Joining an existing search is unchanged. A focused entity queues a depth search only when its link is relevant.

- [ ] **Step 1: Write the failing tests.**
  - `TestDiscoverSkipsIrrelevantEvent`: a trusted post's event on an active entity linked at 30 creates no query; at 70 or NULL it does.
  - `TestDiscoverJoinsWhenIrrelevant`: an entity linked at 30 still joins an existing recent query for the same event.
  - `TestDiscoverDepthOnlyRelevant`: a focused entity linked at 10 queues no depth query; at 60 it does.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/adapter/search/ -run 'Irrelevant|DepthOnlyRelevant' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the same command, then the full suite.** Expected: PASS.
- [ ] **Step 5: Commit** `Search only for entities a post is about`.

### Task 4: Filter the public feed by relevance

**Files:**
- Modify: `internal/core/domain/post.go` (PostFilter), `internal/adapter/postgres/post.go`, `internal/core/service/posts/route.go`
- Test: `internal/adapter/postgres/post_test.go`, `internal/core/service/posts/route_test.go`

**Interfaces:**
- Produces: `domain.PostFilter.MinRelevance int` (default `domain.RelevantThreshold`). `entityFilter` matches a link with `relevance IS NULL OR relevance >= MinRelevance`. A post's `entities` lists relevant links only.
- The route reads `minRelevance`: absent gives 50; an integer 0 to 100 is used; anything else answers 400 with `domain.ErrInvalidFilter`.

- [ ] **Step 1: Write the failing tests.**
  - `TestListPostsMinRelevance`: posts linked to one entity at 90, NULL and 20: the default lists the first two; `MinRelevance` 0 lists all three; 95 lists only the NULL one.
  - `TestPostEntitiesRelevantOnly`: a post linked at 90 to A and 20 to B has `entities` [A] in GetPost and ListPosts.
  - `TestListPostsMinRelevanceRoute`: `minRelevance` absent passes 50; `0` passes 0; `abc`, `-1` and `101` answer 400 without calling the store.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/adapter/postgres/ ./internal/core/service/posts/ -run 'MinRelevance|PostEntitiesRelevantOnly' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the same command, then the full suite.** Expected: PASS.
- [ ] **Step 5: Commit** `Filter the entity feed by relevance`.

### Task 5: Ask for scores in the enrich prompt

**Files:**
- Modify: `internal/core/service/enrich/prompts/enrich.md`
- Test: `internal/core/service/enrich/prompt_test.go`, `internal/core/service/enrich/enrich_test.go`

**Interfaces:**
- Consumes: Task 1's `ExtractedEntity` fields.
- The entity section allows entities mentioned in context, at most five, most relevant first, and asks for `relevance` with the anchors 90 to 100 main subject, 60 to 89 a party to the main event or a central part of it, 20 to 59 discussed as context, 0 to 19 a passing mention, and `sentiment` from -1 to 1 toward that entity from its own point of view, 0 neutral or mixed. The ban on sentiment and market-direction tags stays.

- [ ] **Step 1: Write the failing tests.**
  - `TestPromptEntityScores`: the rendered system prompt contains "At most five entities", the four relevance anchors, the sentiment range, and still contains the ban on sentiment tags; it no longer says "never ones mentioned in passing".
  - `TestEnrichStoresEntityScores`: the fake LLM returns an entity with relevance 85 and sentiment 0.5; after Enrich the link has those scores.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/core/service/enrich/ -run 'PromptEntityScores|EnrichStoresEntityScores' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** No `{{` changes beyond the template's existing actions.
- [ ] **Step 4: Run the same command, then the full suite.** Expected: PASS.
- [ ] **Step 5: Commit** `Ask DeepSeek for entity relevance and sentiment`.

### Task 6: Docs

**Files:**
- Modify: `docs/kb/entities.md`, `docs/kb/search-discovery.md`, `docs/kb/change-feed.md`, `docs/kb/roadmap.md` (step 4 status)

- [ ] **Step 1:** `entities.md`: the scores, the five-entity cap, relevant links, creation at 50, `minRelevance`, `entities` on posts, defaults.
- [ ] **Step 2:** `search-discovery.md`: the relevance gate on event and depth searches. `change-feed.md`: the two link snapshot fields. `roadmap.md`: step 4 built.
- [ ] **Step 3: Commit** `Document relevance and sentiment`. Short plain sentences, no em-dashes, no parentheticals.
