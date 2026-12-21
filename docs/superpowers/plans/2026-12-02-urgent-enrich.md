# Urgent Enrich Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Posts Jev scores urgent are enriched within minutes at any hour, calling DeepSeek at peak under a daily cap; everything else still waits for off peak.

**Architecture:**
- **Score.** Step 1's Jev call asks `urgent` next to `article`; the score is saved with the raw post's status.
- **Gate.** Enrich, while DeepSeek's schedule is closed, lets an urgent post through: after Jev's tag scoring it claims a peak slot on the raw post, then calls DeepSeek with `port.Request.Peak`, which skips the adapter's peak gate.
- **Catch-up.** A second loop ticks while the schedule is closed and enriches urgent posts the live queue missed.

**Tech Stack:** Go, pgx v5, tern migrations, Postgres 18, Jev (Typesafe), DeepSeek.

**Spec:** `docs/superpowers/specs/2026-12-02-urgent-enrich-design.md`

## Global Constraints

- **Branch.** `claude/latency`, stacked on `claude/gifted-goldberg-b0788e` (PR #9). Migrations 001 to 005 are never edited. The new file is `internal/migrations/006_urgency.sql`. No `{{` in SQL.
- **Urgency question**, verbatim:
  - Instructions: "Is this news a reader would need within the hour: a new event, decision, result or announcement, published while it is still unfolding?"
  - True: "A fresh report of something that just happened or was just announced."
  - False: "Analysis, opinion, background, guides, features, or coverage of something days old."
- **Values.** Urgency threshold `0.8`. Peak cap `200` per UTC day. Urgency age limit `6 * time.Hour` since `fetched_at`. Peak catch-up batch `20`, gap `5 * time.Minute`, newest first.
- **Acceptance** is decided by `article` alone. Urgency never accepts or rejects a post.
- **Slot** is claimed after Jev's tag scoring, right before the DeepSeek call. A post that holds a slot keeps it on retry. `rushed_at` means attempted at peak.
- **Only enrich** sets `port.Request.Peak`, and only with a granted slot.
- **DB tests** run on the embedded Postgres: `env -u TEST_POSTGRES_CONN go test ...`. Never read `.env`.
- **Go style** per `~/.claude/CLAUDE.md`: `any`, wrapped errors in leaf calls, guard clauses, default assignment, terse comments. `gofmt -l ./internal ./cmd` prints nothing.
- **Commits.** One purpose per commit. Never push.

## Review Focus

- **The cap under concurrency.** Five enrich workers claiming the last slot at once grant exactly one. Task 1.
- **A post fetched 7 hours ago** with a high score is not urgent and uses no slot. Task 5.
- **Jev fails on tag scoring at peak.** No slot is used and `rushed_at` stays NULL. Task 5.
- **The UTC day rolls over.** Slots from yesterday do not count toward today's cap. Task 1.
- **A holiday inside a closed window.** `TickClosed` does not tick when `Open` reports a holiday. Task 3.

---

### Task 1: Store urgency and peak slots

**Files:**
- Create: `internal/migrations/006_urgency.sql` (the SQL in the spec's Storage section)
- Modify: `internal/core/domain/post.go` (RawPost), `internal/adapter/postgres/raw_post.go`
- Test: `internal/adapter/postgres/raw_post_test.go`, `internal/migrations/migrations_test.go` (TestFilesListsMigrations lists `006_urgency.sql`)

**Interfaces:**
- Produces: `domain.RawPost.Urgency *float64 \`json:"urgency"\``, `domain.RawPost.RushedAt *time.Time \`json:"rushedAt"\``, both read by `rawPostColumns`.
- Produces: `func (s *RawPostStore) SaveStatus(ctx context.Context, id, status string, urgency *float64) error` sets both in one UPDATE.
- Produces: `func (s *RawPostStore) ClaimPeakSlot(ctx context.Context, id string, limit int) (bool, error)`: true when the post already holds a slot, or when it gets one because fewer than `limit` raw posts have `rushed_at` in the current UTC day; one statement.
- Produces: `func (s *RawPostStore) ListUrgent(ctx context.Context, limit int, minAge, maxAge time.Duration, threshold float64, maxRetries int) ([]string, error)`: ids of raw posts not yet enriched, eligible like `ListUnenriched`, with `urgency >= threshold`, `created_at` older than `minAge`, `fetched_at` newer than `maxAge`, newest `fetched_at` first.
- `Reclaim` sets `urgency` and `rushed_at` to NULL.

- [ ] **Step 1: Write the failing tests.**
  - `TestSaveStatusUrgency`: SaveStatus with 0.9 stores status and urgency; with nil stores NULL. GetRawPost answers them.
  - `TestReclaimClearsUrgency`: a post with urgency and rushed_at set has both NULL after Reclaim.
  - `TestClaimPeakSlot`: limit 2: three posts claim, the first two get true, the third false; the first claims again and gets true without a third row being counted; a `rushed_at` set to yesterday does not count.
  - `TestClaimPeakSlotConcurrent`: limit 1, five goroutines claim five different posts at once; exactly one gets true.
  - `TestListUrgent`: from posts with urgency 0.9 and 0.5, fetched 1h and 7h ago, accepted and already enriched: only the accepted, unenriched, 0.9, 1h post is returned; two eligible posts come newest `fetched_at` first.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/adapter/postgres/ ./internal/migrations/ -run 'Urgency|ClaimPeakSlot|ListUrgent|FilesListsMigrations' -v`. Expected: FAIL.
- [ ] **Step 3: Implement** the migration, fields and store methods.
- [ ] **Step 4: Run the same command, then the full suite.** Expected: PASS.
- [ ] **Step 5: Commit** `Store urgency and peak slots on raw posts`.

### Task 2: Score urgency in step 1

**Files:**
- Modify: `internal/core/service/source/quality.go`, `internal/core/service/source/sourced.go` (`saveStatus`)
- Test: `internal/core/service/source/quality_test.go`

**Interfaces:**
- Consumes: Task 1's `RawPostStore.SaveStatus` and `RawPost.Urgency`.
- Produces: `func judge(ctx context.Context, c port.Classifier, calls *slog.Logger, title, markdown string) (article, urgency float64, err error)` replacing `isArticle`; one `Noul` call with questions `article` and `urgent`.
- `checkQuality` sets `p.Urgency` whenever Jev ran, accepted or rejected; `saveStatus` calls `SaveStatus(ctx, p.ID, p.Status, p.Urgency)`.
- The quality step row's output gains `urgency`.

- [ ] **Step 1: Write the failing tests.**
  - `TestJudgeAsksArticleAndUrgent`: the fake classifier sees exactly the questions `article` and `urgent` in one call, with the urgent question's instructions and criteria verbatim from the Global Constraints, and judge returns both scores.
  - `TestCheckQualitySetsUrgency`: article 0.9 and urgent 0.85 give `accepted` and `Urgency` 0.85; article 0.5 and urgent 0.95 give `rejected`.
  - `TestCheckQualityMissingUrgency`: the classifier returns `port.ErrIncomplete`; the post stays `pending`, as any Jev error does today.
  - `TestCheckQualityNoClassifier`: with no classifier the post is accepted and `Urgency` is nil.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/core/service/source/ -run 'Judge|CheckQuality' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the same command, then the full suite.** Expected: PASS.
- [ ] **Step 5: Commit** `Ask Jev whether a post is urgent in the quality check`.

### Task 3: Tick while the schedule is closed

**Files:**
- Modify: `internal/lib/schedule/schedule.go`
- Test: `internal/lib/schedule/schedule_test.go`

**Interfaces:**
- Produces: `func (s Schedule) TickClosed(ctx context.Context, interval time.Duration) <-chan time.Time`: sends while `!s.Active(now)`, sleeps until the schedule closes again otherwise, and closes the channel when ctx ends.

- [ ] **Step 1: Write the failing tests.**
  - `TestTickClosedWhileClosed`: a schedule closed all day ticks three times within a second at a 1ms interval; the channel closes after cancel.
  - `TestTickClosedWhileActive`: `Always` does not tick within 50ms.
  - `TestTickClosedHoliday`: a schedule closed all day with `Open` returning true does not tick within 50ms.
- [ ] **Step 2: Run** `go test ./internal/lib/schedule/ -run TickClosed -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** While active, sleep until the next time the schedule is closed; checking once a minute is fine.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `Tick while a schedule is closed`.

### Task 4: Let a request call DeepSeek at peak

**Files:**
- Modify: `internal/core/port/robot.go`, `internal/adapter/robot/deepseek.go`
- Test: `internal/adapter/robot/deepseek_test.go`

**Interfaces:**
- Produces: `port.Request.Peak bool`. With it set, the DeepSeek adapter does not refuse the call at peak.
- `func (d deepSeek) gate(now time.Time, peak bool) error` replaces `gate()`; `Prompt` and `Unmarshal` pass `time.Now()` and `req.Peak`.

- [ ] **Step 1: Write the failing test** `TestGatePeak`: at a weekday 07:00 UTC, `gate(t, false)` wraps `port.ErrPeakHours`, `gate(t, true)` is nil; at 12:00 UTC both are nil.
- [ ] **Step 2: Run** `go test ./internal/adapter/robot/ -run TestGatePeak -v`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `Let a request call DeepSeek at peak`.

### Task 5: Enrich urgent posts at peak

**Files:**
- Modify: `internal/core/service/enrich/enrich.go`, `internal/core/service/enrich/run.go`
- Test: `internal/core/service/enrich/enrich_test.go`, `internal/core/service/enrich/run_test.go`

**Interfaces:**
- Consumes: Task 1's `ClaimPeakSlot` and `ListUrgent`, Task 3's `TickClosed`, Task 4's `port.Request.Peak`.
- Produces in package enrich: constants `urgencyThreshold = 0.8`, `peakCap = 200`, `urgencyMaxAge = 6 * time.Hour`.
- The enrich step row output gains `peak` and `urgency` when the call ran at peak; a denied slot writes the step row with reason `cap reached`.

- [ ] **Step 1: Write the failing tests**, with the fake LLM's schedule closed:
  - `TestEnrichUrgentAtPeak`: urgency 0.9, fetched 10 minutes ago: the post is enriched, the fake LLM saw `Peak: true`, `rushed_at` is set, the step row has `peak: true`.
  - `TestEnrichNotUrgentAtPeak`: urgency 0.5: no LLM call, no post, `rushed_at` NULL.
  - `TestEnrichUrgentTooOld`: urgency 0.9, fetched 7 hours ago: no LLM call, `rushed_at` NULL.
  - `TestEnrichCapReached`: 200 other raw posts rushed today: no LLM call, no post, the step row says `cap reached`.
  - `TestEnrichJevFailsAtPeak`: the classifier errors on tag scoring: no LLM call and `rushed_at` stays NULL.
  - `TestEnrichOpenSchedule`: with the schedule open the call has `Peak: false` and `rushed_at` stays NULL.
  - `TestPeakCatchUp` in run_test.go: with the schedule closed, an urgent accepted post older than 5 minutes is enriched by the peak catch-up, and a non-urgent one is not.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/core/service/enrich/ -run 'Peak|Urgent|CapReached|JevFailsAtPeak|OpenSchedule' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** In `enrich`, replace the early schedule return with: closed and not urgent returns as today; closed and urgent continues; after Jev's tags, claim a slot before the DeepSeek call; set `Peak` on the request when closed. Add the peak catch-up goroutine in `Run`, looping on `TickClosed` and enriching `ListUrgent` ids.
- [ ] **Step 4: Run the same command, then the full suite and `go vet ./...`.** Expected: PASS.
- [ ] **Step 5: Commit** `Enrich urgent posts at peak under a daily cap`.

### Task 6: Docs

**Files:**
- Modify: `docs/kb/enrich.md`, `docs/kb/quality-gate.md`

- [ ] **Step 1:** `quality-gate.md`: the urgent question, verbatim, its storage and that it never decides acceptance.
- [ ] **Step 2:** `enrich.md`: the peak path, the cap, the 6-hour age limit, the peak catch-up and the defaults; the open question about exposing urgency.
- [ ] **Step 3: Commit** `Document urgent enrich`. Short plain sentences, no em-dashes, no parentheticals.
