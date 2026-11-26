# Change Feed Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A public, append-only change feed of posts, entities, links, sources and tags in commit order, plus `fetchedAt` and source trust on posts and a stable UUID on entities.

**Architecture:**
- **Schema.** `005_changes.sql` adds `entities.id`, `fetched_at` on raw posts and posts, the `change_clock` and `changes` tables, snapshot functions and a deferred trigger that gives pending changes their position and snapshot at commit.
- **Record.** Each store write inserts a pending `changes` row in its own transaction. The trigger does the rest, so no write can forget a flush.
- **Read.** `GET /changes?after=<pos>` pages through committed changes by `pos`.
- **Reconcile.** On start, the api records what has no change yet, which covers the history and any deploy-window gap.

**Tech Stack:** Go, pgx v5, tern migrations, Postgres 18, PL/pgSQL.

**Spec:** `docs/superpowers/specs/2026-11-25-change-feed-design.md`

## Global Constraints

- **Migrations.** `001` to `004` are never edited. The new file is `internal/migrations/005_changes.sql`. No `{{` in SQL. It must work with the running old api: no new `NOT NULL` column without a default.
- **Kinds** are exactly `post`, `entity`, `post_entity`, `source`, `tag`. **Ops** are exactly `created`, `updated`, `removed`.
- **Refs.** Post, entity and source by UUID. Tag by key. A link by `<post id>:<entity id>`.
- **Snapshots** have exactly the fields in the spec's Snapshots section, camelCase, timestamps as RFC 3339.
- **Removed** snapshots are built when recorded, before the delete, and add `mergedInto` (entity UUID, or tag key).
- **Trusted** is `enabled AND status = 'active'`. **Origin** is `discovered` when a `source_discovered_by_post` row exists, else `manual`.
- **Page size** 50 by default, at most 200, through `query.Filter.GetLimit`.
- **Retention.** Change rows are never updated after commit and never deleted.
- **Go style** per `~/.claude/CLAUDE.md`: `any`, wrapped errors in leaf calls, guard clauses, default assignment, terse comments.
- **DB tests** need `TEST_POSTGRES_CONN`. Without it they skip and prove nothing. Ask the user for the conn string; never read `.env`.
- **Commits.** One purpose per commit. Never push.

## Review Focus

- **Out-of-order commits.** A transaction that recorded first but commits second gets the higher position. Task 1.
- **A cursor past the end, malformed or negative.** Past the end answers no changes and the same cursor; malformed or negative is a 400. Task 2.
- **A resync.** The post records `updated`, keeps its id and `fetchedAt`. Tasks 4 and 6.
- **A second start.** Reconcile records nothing when nothing changed. Task 3.
- **A merge where the target already links the post.** No second `post_entity created` for that pair; the source link still records `removed`. Task 8.

---

### Task 1: Migration, snapshots and the commit trigger

**Files:**
- Create: `internal/migrations/005_changes.sql`
- Create: `internal/core/domain/change.go`
- Create: `internal/adapter/postgres/change.go`
- Test: `internal/adapter/postgres/change_test.go`, `internal/migrations/migrations_test.go`

**Interfaces:**
- Produces, SQL: tables and columns from the spec's Schema section, with `changes` exactly as the spec writes it. Functions `post_change(UUID)`, `entity_change(UUID)`, `post_entity_change(UUID, UUID)`, `source_change(UUID)`, `tag_change(TEXT)`, `change_data(kind TEXT, ref TEXT)` dispatching to them, all `RETURNS JSONB`. Trigger function `flush_changes()` and `CREATE CONSTRAINT TRIGGER changes_flush AFTER INSERT ON changes DEFERRABLE INITIALLY DEFERRED FOR EACH ROW`.
- Produces, Go, `domain`: `type Change struct { ID string \`json:"id"\`; Kind string \`json:"kind"\`; Op string \`json:"op"\`; At time.Time \`json:"at"\`; Data json.RawMessage \`json:"data"\` }`, constants `ChangePost`, `ChangeEntity`, `ChangePostEntity`, `ChangeSource`, `ChangeTag`, `OpCreated`, `OpUpdated`, `OpRemoved`, `OriginManual`, `OriginDiscovered`.
- Produces, Go, `postgres`: `func record(ctx context.Context, tx pgx.Tx, kind, op, ref string) error` inserting a pending row. Test helper in `change_test.go`: `func changesOf(t *testing.T, db *database.Database, kind, ref string) []domain.Change` ordered by `pos`, committed rows only.

`flush_changes()`, since the tests do not pin it:

```sql
-- Fires per row at commit. The first call flushes every pending row of the transaction.
IF NOT EXISTS (SELECT 1 FROM changes WHERE xid = pg_current_xact_id() AND pos IS NULL) THEN RETURN NULL; END IF;
-- A later created or updated of the same row folds into the first; removed stays its own change.
DELETE FROM changes c USING changes f WHERE <both pending in this xid, same kind and ref, f.rec < c.rec, neither removed>;
SELECT count(*) INTO n FROM changes WHERE <pending in this xid>;
UPDATE change_clock SET pos = pos + n RETURNING pos - n INTO base;
UPDATE changes c SET pos = base + rn, data = COALESCE(c.data, change_data(c.kind, c.ref))
FROM (SELECT rec, row_number() OVER (ORDER BY rec) AS rn FROM changes WHERE <pending in this xid>) o WHERE c.rec = o.rec;
RETURN NULL;
```

- [ ] **Step 1: Write the failing tests** in `change_test.go`, each inserting fixtures with plain SQL, then recording through `record` in `pgx.BeginFunc`:
  - `TestRecordGivesPositionAtCommit`: two records in one transaction get `pos` n and n+1, in record order, and non-null `data`.
  - `TestRecordCommitOrder`: transaction A records, transaction B records and commits, then A commits. B's `pos` < A's `pos`.
  - `TestRecordCollapses`: `entity created` then `entity updated` for one ref in one transaction leave exactly one change, op `created`, whose `data.status` is the final status.
  - `TestRecordRollback`: a rolled-back transaction leaves no change and does not move `change_clock`.
  - `TestSnapshots`: `post_change` has exactly the post keys in the spec, `tags` holds a proposed key too, and `source` is `{"trusted": false, "status": "proposed", "origin": "discovered"}` for a source with a `source_discovered_by_post` row. `entity_change` has `id`, `key`, `name`, `kind`, `status`, `enabled`, `tags`, `aliases`, `createdAt` and no `focus` or `terms`. `post_entity_change`, `source_change` and `tag_change` have exactly their spec keys.
- [ ] **Step 2: Write the failing migration test** `TestFetchedAtBackfill` in `migrations_test.go`: migrate to 4, insert a raw post with content and `created_at` 2026-01-02, its post with `created_at` 2026-01-03, and a raw post without content; migrate to 5. The post's `fetched_at` is 2026-01-02, the content raw post's `fetched_at` is 2026-01-02, the empty one is NULL, and every entity has a distinct `id`.
- [ ] **Step 3: Run** `go test ./internal/adapter/postgres/ ./internal/migrations/ -run 'TestRecord|TestSnapshots|TestFetchedAtBackfill' -v` with `TEST_POSTGRES_CONN` set. Expected: FAIL, no `changes` table.
- [ ] **Step 4: Write `005_changes.sql`, `domain/change.go` and `record`.**
- [ ] **Step 5: Run the same command.** Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 6: Commit** `git commit -m "Record changes and give them their position at commit"`.

### Task 2: `GET /changes`

**Files:**
- Modify: `internal/adapter/postgres/change.go`
- Create: `internal/core/service/changes/route.go`, `internal/core/service/changes/route_test.go`
- Modify: `cmd/main.go` (route only)
- Test: `internal/adapter/postgres/change_test.go`

**Interfaces:**
- Consumes: Task 1's `domain.Change`, `record`.
- Produces: `type ChangeStore struct`, `func NewChangeStore(db *database.Database) ChangeStore`, `func (s *ChangeStore) ListChanges(ctx context.Context, after int64, limit int) ([]domain.Change, error)` ordered by `pos`, `pos > after`. In `changes`: `type Store interface { ListChanges(ctx context.Context, after int64, limit int) ([]domain.Change, error) }`, `func Routes(mux *http.ServeMux, s Store, l *slog.Logger)`, response `{"changes": [...], "cursor": "<pos>"}`.

- [ ] **Step 1: Write the failing tests.**
  - `TestListChanges` (store): three committed changes; `after=0, limit=2` gives the first two; `after` = second's pos gives the third; `after` = third's pos gives none.
  - `TestListChangesRoute` (route, fake store): no `after` passes 0; `after=abc` and `after=-1` answer 400; `limit=500` passes 200; an empty page answers `{"changes":[],"cursor":"<after>"}`; a page answers the last change's id as `cursor`.
- [ ] **Step 2: Run** `go test ./internal/adapter/postgres/ ./internal/core/service/changes/ -run 'TestListChanges' -v`. Expected: FAIL, undefined.
- [ ] **Step 3: Implement** `ListChanges` and the route. `id` is `pos` as a decimal string. Wire `changes.Routes(mux, &changeStore, l.WithGroup("changes"))` next to `posts.Routes`.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Serve committed changes at GET /changes"`.

### Task 3: Reconcile at startup

**Files:**
- Modify: `internal/adapter/postgres/change.go`, `cmd/main.go`
- Test: `internal/adapter/postgres/change_test.go`

**Interfaces:**
- Consumes: Task 1's snapshot functions, `ChangeStore`.
- Produces: `func (s *ChangeStore) Reconcile(ctx context.Context) (int, error)`, the number of changes recorded, in one transaction.

- [ ] **Step 1: Write the failing tests.**
  - `TestReconcileHistory`: a source, a tag, an entity, a post and a link inserted with plain SQL, none recorded. `Reconcile` records 5 `created` changes in the order source, tag, entity, post, link.
  - `TestReconcileTwice`: a second `Reconcile` returns 0.
  - `TestReconcileUpdated`: after the first run, `UPDATE entities SET status = 'active'` and `UPDATE tags SET enabled = false` with plain SQL. `Reconcile` returns 2: `entity updated`, `tag updated`.
  - `TestReconcileRemovedLink`: after the first run, `DELETE FROM post_entities` with plain SQL. `Reconcile` records `post_entity removed` with the last snapshot as `data`.
- [ ] **Step 2: Run** `go test ./internal/adapter/postgres/ -run TestReconcile -v`. Expected: FAIL.
- [ ] **Step 3: Implement `Reconcile`** as set-based inserts into `changes`: created per kind by `created_at` where no change has that ref; updated where the latest change's `data` is distinct from the current snapshot (sources, tags, entities only); removed for links whose latest change is not `removed` and whose row is gone, with that change's `data`. Call it in `app()` after the stores are built and before any worker starts; log the count; fail start on error.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Record unrecorded rows when the api starts"`.

### Task 4: Fetch time on posts

**Files:**
- Modify: `internal/core/domain/post.go`, `internal/adapter/postgres/raw_post.go`, `internal/adapter/postgres/post.go`, `internal/core/service/enrich/enrich.go`
- Test: `internal/adapter/postgres/raw_post_test.go`, `internal/adapter/postgres/post_test.go`

**Interfaces:**
- Produces: `domain.RawPost.FetchedAt *time.Time \`json:"fetchedAt"\``; `domain.Post.FetchedAt time.Time \`json:"fetchedAt"\``. `SavePost` writes `p.FetchedAt` on insert and never overwrites it.

- [ ] **Step 1: Write the failing tests.**
  - `TestSaveContentFetchedAt`: the first `SaveContent` sets `FetchedAt`; `Reclaim` then a second `SaveContent` leave it unchanged while `CreatedAt` moves.
  - `TestSavePostFetchedAt`: insert with `FetchedAt` T1; a stale overwrite with `FetchedAt` T2 keeps T1. `GetPost` and `ListPosts` answer `fetchedAt` T1.
- [ ] **Step 2: Run** `go test ./internal/adapter/postgres/ -run 'FetchedAt' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** `SaveContent` sets `fetched_at = COALESCE(fetched_at, now())` and returns it; `rawPostColumns` reads it; enrich sets `post.FetchedAt` from the raw post's `FetchedAt`, falling back to its `CreatedAt`; `postsQuery` selects `p.fetched_at`.
- [ ] **Step 4: Run the same command, then `go test ./...`.** Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Keep the first fetch time on raw posts and posts"`.

### Task 5: Source trust and origin on posts

**Files:**
- Modify: `internal/core/domain/post.go`, `internal/adapter/postgres/post.go`
- Test: `internal/adapter/postgres/post_test.go`

**Interfaces:**
- Produces: `type PostSource struct { Trusted bool \`json:"trusted"\`; Status string \`json:"status"\`; Origin string \`json:"origin"\` }`, `domain.Post.Source PostSource \`json:"source"\``.

- [ ] **Step 1: Write the failing test** `TestPostSource`: posts from an enabled active manual source, an enabled proposed source created by `CreateProposed`, and a disabled active source answer `{true, active, manual}`, `{false, proposed, discovered}`, `{false, active, manual}` in `GetPost` and `ListPosts`.
- [ ] **Step 2: Run** `go test ./internal/adapter/postgres/ -run TestPostSource -v`. Expected: FAIL.
- [ ] **Step 3: Implement** with a join on `sources` and an `EXISTS` on `source_discovered_by_post` in `postsQuery`.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Show the source's trust and origin on posts"`.

### Task 6: Post changes

**Files:**
- Modify: `internal/adapter/postgres/post.go`
- Test: `internal/adapter/postgres/post_test.go`

**Interfaces:**
- Consumes: `record`, `changesOf`.

- [ ] **Step 1: Write the failing test** `TestSavePostRecords`: an insert records `post created`; a stale overwrite records `post updated` with the same ref; a call where the post is current records nothing.
- [ ] **Step 2: Run** `go test ./internal/adapter/postgres/ -run TestSavePostRecords -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** `SavePost` adds `(xmax = 0) AS inserted` to `RETURNING` and calls `record` with `created` or `updated`.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Record post changes"`.

### Task 7: Entity changes from linking, and the entity id

**Files:**
- Modify: `internal/adapter/postgres/entity.go`, `internal/core/domain/entity.go`
- Test: `internal/adapter/postgres/entity_test.go`

**Interfaces:**
- Produces: `domain.PublicEntity.ID string \`json:"id"\``.

- [ ] **Step 1: Write the failing tests.**
  - `TestLinkRecords`: a trusted post naming a new entity records `entity created` then `post_entity created`; linking the same pair again records nothing; an untrusted post linking an existing entity records only `post_entity created`.
  - `TestPromoteRecords`: the post that tips promotion records `entity updated`, or folds into `entity created` with `status` `active` when the same transaction created it.
  - `TestPublicEntityID`: `ListPublic` and `GetPublic` answer the entity's `id`, unchanged after `PatchEntity` renames it.
- [ ] **Step 2: Run** `go test ./internal/adapter/postgres/ -run 'TestLinkRecords|TestPromoteRecords|TestPublicEntityID' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** `linkEntity` records on its `RETURNING` rows only; the link insert gains `RETURNING`. `promoteEntity` gains `RETURNING key` and records when a row comes back. Refs use the entity's `id`.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Record entity and link changes from enrich"`.

### Task 8: Entity changes from the admin

**Files:**
- Modify: `internal/adapter/postgres/entity.go`
- Test: `internal/adapter/postgres/entity_test.go`

- [ ] **Step 1: Write the failing tests.**
  - `TestPatchEntityRecords`: changing `name`, `kind` or `enabled` records `entity updated`; a focus-only patch and a patch to the same values record nothing.
  - `TestSetEntityTagsRecords`: records `entity updated`.
  - `TestMergeEntitiesRecords`: `from` links posts P1 and P2, `to` already links P2. The merge records `post_entity created` for P1 with `to` only, `post_entity removed` for both `from` links, `entity removed` for `from` with `mergedInto` = `to`'s id and `from`'s last name, and `entity updated` for `to` with `from`'s key in `aliases`.
- [ ] **Step 2: Run** `go test ./internal/adapter/postgres/ -run 'TestPatchEntityRecords|TestSetEntityTagsRecords|TestMergeEntitiesRecords' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** `PatchEntity` compares with `IS DISTINCT FROM` in its `UPDATE ... RETURNING`. `MergeEntities` records removed links and the removed entity with their snapshot as `data` before its `DELETE`.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Record entity changes from the admin"`.

### Task 9: Tag changes

**Files:**
- Modify: `internal/adapter/postgres/tag.go`
- Test: `internal/adapter/postgres/tag_test.go`

- [ ] **Step 1: Write the failing tests.**
  - `TestSaveProposalsRecords`: a new key records `tag created`; an existing key records nothing.
  - `TestPromoteTagsRecords`: a promotion records `tag updated`; a key that stays proposed records nothing.
  - `TestSetTagEnabledRecords`: a change records `tag updated`; setting the same value records nothing.
  - `TestMergeTagRecords`: records `tag removed` for `from` with `mergedInto` = `to`, then `tag updated` for `to`, and no post change.
- [ ] **Step 2: Run** `go test ./internal/adapter/postgres/ -run 'Records$' -v`. Expected: the four tag tests FAIL.
- [ ] **Step 3: Implement.** `SetTagEnabled` stays one statement: a CTE of `UPDATE ... WHERE enabled IS DISTINCT FROM $2 RETURNING key` feeding `INSERT INTO changes`.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Record tag changes"`.

### Task 10: Source changes

**Files:**
- Modify: `internal/adapter/postgres/source.go`
- Test: `internal/adapter/postgres/source_test.go`

- [ ] **Step 1: Write the failing tests.**
  - `TestCreateSourceRecords`: `CreateSource` records `source created` with `origin` `manual`.
  - `TestCreateProposedRecords`: records `source created` with `origin` `discovered`, `trusted` false.
  - `TestReviewSourceRecords`: approving records `source updated` with `trusted` true; disabling records `source updated` with `trusted` false.
- [ ] **Step 2: Run** `go test ./internal/adapter/postgres/ -run 'Source.*Records' -v`. Expected: FAIL.
- [ ] **Step 3: Implement.** `ReviewSource` stays one statement through a CTE, keeping its `was` result.
- [ ] **Step 4: Run the same command, then `go build ./... && go vet ./... && go test ./...`.** Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Record source changes"`.

### Task 11: Docs

**Files:**
- Create: `docs/kb/change-feed.md` from `docs/kb/_template.md`
- Modify: `docs/kb/index.md`, `docs/kb/entities.md`, `docs/kb/post-linking.md`, `docs/kb/trust-model.md`, `docs/kb/source-lifecycle.md`, `docs/kb/rollout.md`

- [ ] **Step 1:** Write `change-feed.md`: the route, kinds, ops, snapshots, commit order, reconcile, and that consumers apply tag and source changes to posts they hold. Link it from `index.md`.
- [ ] **Step 2:** `entities.md`: the `id`, and that merges and status changes reach the feed. Add `fetchedAt` and `source` to the posts API wherever it is listed.
- [ ] **Step 3:** In the four stale pages, mark `post_links`, `discovery_events`, `sources.origin`, `dormant`, `fetch_failures`, `status_changed_at`, `FlagSources` and `Revive` as not built since `d1b99ca`. State source statuses as `proposed | active | flagged` and trusted as `enabled AND status = 'active'`.
- [ ] **Step 4: Commit** `git commit -m "Document the change feed"`.
