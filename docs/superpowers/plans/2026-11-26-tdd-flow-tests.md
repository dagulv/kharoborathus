# TDD flow tests: checklist

> **For agentic workers:** REQUIRED: use the `tdd-guard:workflow` skill for every task that touches `cmd/` or `internal/` Go files. Test-writer (high effort) writes the failing test, implementer (medium) makes it pass, reviewer checks the journal. Steps use `- [ ]`. One commit per task. Never push.

**Goal:** Every step of the event chain has a test that pins its contract, and those tests actually run.

**Why:** 382 Go tests exist, but ~179 need Postgres and silently skip when `TEST_POSTGRES_CONN` is unset. Tasks 1-2 replace the skip with an embedded Postgres. That includes the tdd-guard stop hook and CI, which runs no tests at all. So the pipeline stage tests mostly never run. The chain itself, step 1 to step 5, has no test.

**Spec:** `docs/superpowers/specs/2026-11-08-event-driven-search-design.md:9-15` for the five steps. `docs/kb/architecture.md:47,64` for the event chain and the no-interfaces-over-stores decision.

## Test types and where each pays off here

| Type | Use in kharoborathus | Runs in |
|---|---|---|
| Pure unit, table-driven | simhash, lang, markdown, keywords, links, prompts, OffPeak, schedule, thresholds | stop hook, CI |
| Step contract, real Postgres via `dbtest` | Each step: given a row, run the step, assert row status, `logs` step rows and the id sent to the next channel. This is the event chain's contract | stop hook, CI |
| Adapter contract, httptest | DeepSeek, Jev, Brave, site fetchers: request shape and error mapping to `port.ErrUnavailable` etc. | stop hook, CI |
| Golden, `testdata/` | Extraction on real captured pages: title, authors, posted_at, lang, markdown. Pins regressions like the en-US lang on Swedish blogs | stop hook, CI |
| Fuzz, Go native | Parsers fed untrusted web input: links, dates, JSON-LD, simhash. Seed corpus runs as plain tests | seeds in CI, fuzzing manual |
| Chain, real Postgres plus fakes for LLM, Jev, Brave, HTTP | One test that a feed post flows through all five steps | CI |
| Mutation, gremlins | Measures whether tests catch bugs. Research: Opus 5 tests caught ~55% of mutants. Use on pure packages only | manual |

Not in scope: frontend/admin tests, LLM prompt-quality evals, interfaces in front of Postgres stores (contradicts `architecture.md:64`), clock injection (use dates relative to `time.Now()` instead).

## Global Constraints

- Fakes are hand-written and implement `internal/core/port` interfaces. No mock libraries.
- DB tests use `internal/lib/dbtest` (`New`, `Seeded`, `Empty`). Never a shared database.
- Assert on persisted state and `logs` step rows, not on internal calls.
- Follow existing test style in the package: helper names, fixture builders, `t.Run` tables.
- Error messages in Go code follow `fmt.Errorf("err <action>: %w", err)`.
- DB tests need no Docker: `dbtest` starts embedded Postgres 18 when `TEST_POSTGRES_CONN` is unset. First run needs network to download binaries and the dictionary.

## Review Focus

1. A DB test skipped in CI looks like a pass. CI must fail on any skip.
2. A full step channel drops ids; the 1-minute catch-up must pick them up. Loop tests must cover the catch-up, not only the channel.
3. Resync and the main pipeline drift apart. Resync currently skips `SetLang` (`resync.go:62` vs `sourced.go:52`).
4. Jev or DeepSeek down mid-step: post must stay retryable (`pending` or `failed` with `retry_count`), never `rejected`.
5. A captured golden page changing upstream must not break tests: goldens read only local `testdata/`.

---

### Task 1: Spike embedded-postgres

Throwaway. Answers the open questions before Task 2 changes `dbtest`. No commit.

**Files:** a scratch `main.go` outside the repo, its own `go.mod`.

- [ ] **Step 1:** `go get github.com/fergusstrange/embedded-postgres/v2@v2.0.1`. Start `NewDatabase(DefaultConfig().Version(V18).Port(<free port>).Storage(Storage{DataDir: <tmp>}))`.
- [ ] **Step 2:** Find the directory that holds `tsearch_data` in the downloaded distribution: `find ~/.cache/embedded-postgres -type d -name tsearch_data`.
- [ ] **Step 3:** Wrap `DownloadProvider` in a `ProviderFunc` that calls its `Acquire`, then copies the two dictionary files into `<Installation.Dir>/<path from step 2>` as `sv_se.affix` and `sv_se.dict`. Start, connect with pgx, run `internal/migrations/001_init.sql`, then `SELECT to_tsvector('ts_swedish', 'bilarna')`. Expected: a stemmed lexeme, no error.
- [ ] **Step 4:** Check `Port(0)`: does `GetPort()` return a free port? If not, take one from `net.Listen("tcp", "127.0.0.1:0")`.
- [ ] **Step 5:** Kill the parent with `kill -9` without calling `Stop`. Expected: no `postgres` process left (`pgrep -f <DataDir>`). This decides whether `dbtest` can start lazily with no `TestMain`.
- [ ] **Step 6:** Time a cold start (first download), a warm start, and one full migration run.
- [ ] **Step 7:** If step 3 fails, try the fallback: `docker build -t kharo-db infra/db`, then [modfin/brrr](https://github.com/modfin/brrr) with `Image: "kharo-db"` and a `SeedFunc` that calls `migrations.Migrate`. brrr hands out a `*pgx.Conn`, so check that `Connection.Config().ConnString()` gives a string `database.NewDatabase` accepts. Docker would then be required, and the stop hook would need DB tests to skip when Docker is down.
- [ ] **Step 8:** Report the results to the user. If step 3 or 5 fails, stop and ask before Task 2.

### Task 2: dbtest uses embedded Postgres and a migrated template

`dbtest.Empty` skips today without `TEST_POSTGRES_CONN`, and `Seeded` runs every migration for every test. After this task, `dbtest` starts a real Postgres 18 per test package when no conn is set, migrates once into a template database, and `Seeded` clones the template per test. This is the template pattern from modfin/brrr.

**Files:** Modify `internal/lib/dbtest/dbtest.go`, `internal/migrations/migrations.go`. Create `internal/lib/dbtest/embedded.go`, `internal/lib/dbtest/dbtest_test.go`. Modify `go.mod`, `go.sum`.

**Interfaces:**
- Produces: `func Conn(t *testing.T) string` in `dbtest`. It returns the admin conn string: `TEST_POSTGRES_CONN` if set, else the URL of a package-wide embedded server started once with `sync.Once`. `Empty` calls it instead of reading the env.
- Produces: `func Files() fs.FS` in `migrations`, returning the embedded `*.sql` files. Only `dbtest` uses it, to hash them.
- Unchanged: `Empty`, `Seeded`, `New`, `RandomHex` keep their signatures. No caller changes.

- [ ] **Step 1:** Tests in `dbtest_test.go`:
  - `TestConnEmbeddedHasSwedish`: `t.Setenv("TEST_POSTGRES_CONN", "")`; `dbtest.Conn(t)` is not empty; `db := dbtest.Seeded(t)`; `SELECT to_tsvector('ts_swedish', 'bilarna')::text` returns a non-empty string.
  - `TestSeededClonesTemplate`: two `Seeded(t)` calls give different database names; a row inserted in one is absent in the other; both have the category seed rows.
  - `TestSeededTemplateNamedByMigrations`: after `Seeded(t)`, `pg_database` has exactly one row with `datistemplate` and a name starting `kharo_tmpl_`.
- [ ] **Step 2:** Run `go test ./internal/lib/dbtest`. Expected: compile failure, `Conn` undefined. That is RED.
- [ ] **Step 3:** Embedded server in `embedded.go`, with what Task 1 found:
  - Version `V18`, matching prod's `postgres:18-alpine`.
  - `DataDir` from `os.MkdirTemp`. `StartParameters`: `fsync=off`, `synchronous_commit=off`, `full_page_writes=off`.
  - Dictionary: download `sv_SE.aff` and `sv_SE.dic` from the pinned URL in `infra/db/Dockerfile`, verify sha256 `b721c9d44bee912feb182b601a1bc2ae3e7dffef660f4130cf2751867488a9dd` and `384a2126eff333f5f6f9790ae892554546f53948d2988c600397cb5ad6ce66e8`, cache them under `os.UserCacheDir()/kharoborathus/dict`. Copy with write-to-temp plus `os.Rename`, since parallel package processes share the cache.
  - No `Stop` call if Task 1 step 5 passed; the supervisor ends the server when the test binary exits. Otherwise ask the user how to stop it.
- [ ] **Step 4:** Template in `dbtest.go`, created once per process with `sync.Once`:
  - Name: `kharo_tmpl_` plus the first 12 hex chars of sha256 over `migrations.Files()` in file-name order. Same migrations give the same name, so a shared `TEST_POSTGRES_CONN` server reuses it across runs and packages. An edited migration gives a new name.
  - Under `pg_advisory_lock(hashtext(<name>))` on the admin conn: if the template exists, use it. Else `CREATE DATABASE`, `migrations.Migrate`, close every connection to it, `ALTER DATABASE <name> IS_TEMPLATE true`.
  - `Seeded`: `CREATE DATABASE kharo_test_<hex> TEMPLATE <name>`, open, drop on cleanup as `Empty` does today. `New` keeps its `TRUNCATE`. `Empty` stays unmigrated for `migrations_test.go`.
  - Errors use `t.Fatalf("err <action>: %v", err)`.
- [ ] **Step 5:** Run `go test ./internal/lib/dbtest`. Expected: PASS.
- [ ] **Step 6:** Run `env -u TEST_POSTGRES_CONN go test -json ./... | grep -c '"Action":"skip"'`. Expected: `0`. Fix any DB test that fails now that it runs, each fix its own commit.
- [ ] **Step 7:** Time `go test ./...` and report it to the user with the Task 1 numbers.
- [ ] **Step 8:** `pgrep postgres` after the run. Expected: only the compose db, if running.
- [ ] **Step 9:** Commit `Start embedded Postgres in dbtest and clone a migrated template`.

### Task 3: CI runs the tests and fails on skips

**Files:** Modify `.github/workflows/deploy.yml`

- [ ] **Step 1:** Add a `test` job on PRs and on main. Steps: checkout and setup-go with the same pinned SHAs as `migrate`; cache `~/.cache/embedded-postgres` and `~/.cache/kharoborathus` with the pinned `actions/cache` SHA the user approves; `go vet ./...`; `go test -json ./... > test.json`.
- [ ] **Step 2:** Fail the job if `test.json` has any `"Action":"fail"`, or any `"Action":"skip"` event that names a `Test`. Packages without test files emit a skip with no `Test`; those are fine. Print the names of skipped tests.
- [ ] **Step 3:** Make `migrate` and the deploy jobs need `test`.
- [ ] **Step 4:** Ask the user before pushing a branch to check it.
- [ ] **Step 5:** Commit `ci: run go tests and fail on skips`.

### Task 4: Resync sets the language

Confirm with the user first that skipping `SetLang` on resync is a bug.

**Files:** Test `internal/core/service/source/resync_test.go`. Modify `internal/core/service/source/resync.go:62`.

- [ ] **Step 1:** Test `TestResyncSourcedSetsLang`: a sourced raw post whose page has `<html lang="en-US">` and Swedish body text. After `Resync`, the stored raw post `Lang` is `sv`. Reuse the existing resync test setup.
- [ ] **Step 2:** Run `go test ./internal/core/service/source -run TestResyncSourcedSetsLang`. Expected: FAIL, lang is `en` or empty.
- [ ] **Step 3:** Add `SetLang` after `SetMarkdown` in the resync stage list.
- [ ] **Step 4:** Run. Expected: PASS.
- [ ] **Step 5:** Commit `Set lang on sourced resync`.

### Task 5: Step 1 pipeline contract

`source.Run` is only tested for backfill routing. Pin the whole stage chain once.

**Files:** Test `internal/core/service/source/sourced_test.go`

- [ ] **Step 1:** `TestRunAcceptsFeedPost`: `fakeFetcher` yields one feed post, a page fetcher returns article HTML, `fakeExtractor` returns content and title, nil classifier, real DB. Assert: raw post status `accepted`, non-empty markdown, `lang` and `simhash` set, logs rows `fetch`, `extract`, `quality_check` in order, and its id arrives on `Enriched` within 5 s.
- [ ] **Step 2:** Table cases in the same test: page fetch error with no feed content → `failed`, no id sent; extractor returns no content → `missing`; a second post with identical text → the status `checkQuality` sets for duplicates (`quality.go:41-91`), no id sent.
- [ ] **Step 3:** `TestRunEnrichedFullDropsNotBlocks`: `Enriched` channel with capacity 0 and no reader. Run returns on ctx cancel and the post is still `accepted` in the DB, so catch-up can take it.
- [ ] **Step 4:** Run the package. These may pass at once: that is fine, they are characterization tests. If one fails, stop and report the bug to the user before fixing it.
- [ ] **Step 5:** Commit `Test the sourced pipeline end to end`.

### Task 6: Source stream scheduling

**Files:** Test `internal/core/service/source/source_test.go` (new)

- [ ] **Step 1:** `TestSourceStreamSkipsDisabled`: two sources, one disabled. One tick with `schedule.Always`. Only the enabled source is routed.
- [ ] **Step 2:** `TestSourceStreamSyncsOnResync`: a source id sent on `resyncs` is routed without waiting for a tick.
- [ ] **Step 3:** Run, then commit `Test source stream scheduling`.

### Task 7: Loop tests for enrich, search and discovered

Only `catchUp` is tested for each. Pin the channel path and shutdown.

**Files:** Tests in `internal/core/service/enrich/run_test.go`, `internal/adapter/search/search_test.go`, `internal/core/service/source/discovered_test.go`

- [ ] **Step 1:** For each loop: an id sent on its input channel is processed (post saved / query searched / discovered post ingested), and `Run` returns within 1 s of ctx cancel.
- [ ] **Step 2:** Enrich: during peak hours (`LLM.Schedule()` closed) the id is not processed and `retry_count` is unchanged.
- [ ] **Step 3:** Run each package. Commit one per package.

### Task 8: Discovered store

**Files:** Test `internal/adapter/postgres/discovered_test.go` (new)

- [ ] **Step 1:** `GetPending` returns `found=false` for a row older than `windowDays` and for a non-pending row. `ListPending` honours `windowDays` and `limit` and returns oldest first if that is the current order (read the SQL, pin what it does). `SetStatus` round-trips. `FromPost` returns the post id.
- [ ] **Step 2:** Run, then commit `Test the discovered store`.

### Task 9: DeepSeek adapter contract

`send`, `Prompt`, `Unmarshal` and `apiError` (`internal/adapter/robot/deepseek.go:65-152,203`) are untested.

**Files:** Test `internal/adapter/robot/deepseek_test.go`. Modify `deepseek.go`.

- [ ] **Step 1:** Tests build `deepseek` with an httptest server URL and `srv.Client()`. Cases: 200 with valid JSON → `Unmarshal` fills the struct; 5xx and connection refused → `errors.Is(err, port.ErrUnavailable)`; truncated answer → `port.ErrIncomplete`; outside off-peak with the gate on → the peak-hours error. Read `apiError` first and pin its current mapping.
- [ ] **Step 2:** Run. Expected: compile failure, the struct has no URL or client field. That is RED.
- [ ] **Step 3:** Move the base URL const and the per-call `&http.Client{}` (line 133) into struct fields, set by `NewDeepSeek`.
- [ ] **Step 4:** Run, then commit `Test DeepSeek error mapping`.

### Task 10: Golden extraction tests

**Files:** Create `internal/adapter/extract/html/testdata/pages/<name>.html`, `<name>.rules.json`, `<name>.golden.json`. Test `internal/adapter/extract/html/golden_test.go`.

- [ ] **Step 1:** Ask the user which 4 to 6 pages to capture. Suggested: a Swedish blog with `lang="en-US"`, a page dated only by JSON-LD, a page dated only by URL, a WordPress post, a page with several authors. Trim each page to its structure with short text, so no full articles are committed.
- [ ] **Step 2:** `TestGolden` loops over `testdata/pages/*.html`. It loads the rules into the existing `fakeStore`, uses `idleLLM`, runs `Content`, `Title`, `Authors`, `PostedAt`. Golden JSON: `{title, authors, posted_at, content_sha256}`. An `-update` flag rewrites goldens.
- [ ] **Step 3:** Add `internal/core/service/source/golden_test.go` for lang and markdown on the same pages' extracted content, golden `{lang, markdown}`.
- [ ] **Step 4:** Run, review every golden by eye, commit `Add golden extraction tests`.

### Task 11: Fuzz the parsers

**Files:** Tests next to each function.

- [ ] **Step 1:** `FuzzNormalizeLink` (`search/links.go:60`): no panic; if ok, normalizing the result again returns the same string.
- [ ] **Step 2:** `FuzzOutboundLinks` (`links.go:25`): no panic; no result has the own host.
- [ ] **Step 3:** `FuzzJSONLDPublished` (`html/field.go:134`), `FuzzParseTime` (`field.go:270`), `FuzzURLDate` (`field.go:179`): no panic; a non-zero time is never after `now`.
- [ ] **Step 4:** `FuzzSimhash` (`source/simhash.go:18`): no panic; same input gives the same hash.
- [ ] **Step 5:** Run each with `-fuzz=<Name> -fuzztime=60s`. Add any crasher under `testdata/fuzz/` as a regression and fix it via tdd-guard workflow. Commit per package.

### Task 12: Chain test

**Files:** Create `internal/flow/flow_test.go`, package `flow_test`, test-only.

- [ ] **Step 1:** Wire the services as `cmd/main.go:112-297` does, with real DB, `schedule.Always`, and fakes: `port.Fetcher` yielding one feed post, `port.PageFetcher` serving canned HTML for the feed post and for one outbound link, `port.Extractor`, `port.LLM` returning one event with keywords, `port.Classifier` accepting all, Brave `Searcher` returning the outbound URL.
- [ ] **Step 2:** `TestChainFeedToDiscoveredPost`: within 10 s there are two posts; the second has a `found_by` log step pointing at the discovery query; `domain.BuildTrace` for it lists every step from `found_by` to `enrich`.
- [ ] **Step 3:** Run. If wiring needs an unexported field, stop and ask the user whether to extract the wiring from `main.go` into a function the test can call.
- [ ] **Step 4:** Commit `Test the event chain end to end`.

### Task 13: Mutation baseline

- [ ] **Step 1:** Install gremlins per gremlins.dev. Do not guess the module path.
- [ ] **Step 2:** Run `gremlins unleash` on `internal/core/service/source`, `internal/adapter/search`, `internal/core/service/enrich`.
- [ ] **Step 3:** For each surviving mutant in quality thresholds, simhash, lang, link filtering and tag thresholds: add a test that kills it. Skip mutants in logging.
- [ ] **Step 4:** Record scores before and after in the commit message. Commit per package.

### Task 14: CLAUDE.md test guide

Short instructions beat long TDD prose (TDAD). Keep it under 30 lines.

**Files:** Create `CLAUDE.md`.

- [ ] **Step 1:** Contents: test commands; DB tests start embedded Postgres unless `TEST_POSTGRES_CONN` is set; the test types table above in 7 lines; fakes over mocks; a step → test file map (step 1 `source/sourced_test.go`, enrich `enrich/enrich_test.go`, discover `search/discover_test.go`, search `search/search_test.go`, discovered `source/discovered_test.go`, chain `internal/flow/flow_test.go`).
- [ ] **Step 2:** Commit `Add CLAUDE.md with test guide`.

---

Noticed, not in scope: `docs/kb/quality-gate.md:10-28` points at deleted files. The search spec says the step 4 filter is DeepSeek; it is Jev. `enrich/capture_test.go` and `source/capture_test.go` are duplicates.
