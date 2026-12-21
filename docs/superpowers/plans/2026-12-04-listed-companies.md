# Listed Companies Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A weekly job loads Nordic listed shares from ESMA FIRDS and their issuers from GLEIF as entities with identifiers, after a one-off monthly replay from January 2018. The entities API returns and looks up the identifiers, and the change feed carries them.

**Architecture:**
- **Store.** One general `entity_identifiers` table, rows with validity, plus `identifier_imports` and `entity_merge_dismissals`. `entity_change` gains `identifiers`.
- **Sources.** A FIRDS adapter lists, downloads and streams the equity full file into listings. A GLEIF adapter turns LEIs into issuers.
- **Job.** A service ticks daily and imports every due publication oldest first: the monthly backfill from 2018 on the first run, then each new weekly file. Per publication it guards against mass closing, applies each company in its own transaction, then closes missing listings.
- **Read side.** Public `identifiers` and `?identifier=&at=` on `GET /entities`. Admin shows identifiers, merge suggestions and the last import.

**Tech Stack:** Go, pgx v5, tern migrations, Postgres 18, `encoding/xml` streaming, `archive/zip`, SvelteKit admin.

**Spec:** `docs/superpowers/specs/2026-12-04-listed-companies-design.md`

## Global Constraints

- **Branch** `claude/listed-companies`, stacked on `claude/relevance`. Migrations 001 to 007 are never edited. The new file is `internal/migrations/008_identifiers.sql` on this branch. It becomes `009` if events' `008_events.sql` merges first. No `{{` in SQL.
- **Schemes** `isin`, `lei`, `org_number`. **Sources** `firds`, `gleif`. `scope` is the venue MIC for `isin`, the GLEIF jurisdiction for `org_number`, `''` for `lei`.
- **Open** means `valid_to IS NULL`. Closed rows never change. `valid_to` is only ever a past time.
- **Valid at t** means `(valid_from IS NULL OR valid_from <= t) AND (valid_to IS NULL OR valid_to > t)`.
- **Nordic venues** `XSTO SSME FNSE XSAT XNGM NMTF XHEL FNFI XCSE DSME FNDK XOSL XOAS MERK XICE FNIS`. **Share CFI prefix** `ES`. Only records with `IssrReq` `true`.
- **Close guard** aborts when closing more than 5% of open `firds` rows.
- **Job tick** 24 hours. **GLEIF batch** 100. **Backfill** the first publication of each month from 2018-01.
- **Imported entities** `kind` `company`, `status` `active`, `enabled` true, `focus` false. Key and name never change after creation.
- **Third-party requests** log through the `calls` logger in `cmd/main.go`.
- **DB tests** run on the embedded Postgres: `env -u TEST_POSTGRES_CONN go test ...`. Never read `.env`. No test hits the network.
- **tdd-guard** is active. Every production change needs a failing test first.
- **Go style** per `~/.claude/CLAUDE.md`. `gofmt -l ./internal ./cmd` prints nothing.
- **Svelte** edits go through the `svelte:svelte-file-editor` agent.
- **Commits.** One purpose per commit. Never push.

## Review Focus

- **A dual-listed ISIN**, Nokia on `XHEL` and `XSTO`: two rows, and `?identifier=isin:FI0009000681` finds one entity. Task 5.
- **Rerunning the same publication** writes nothing and records no change. Task 5 and Task 8.
- **Two company entities share the short name**: no match, a new entity is created. Task 5.
- **A future `TermntnDt`** leaves the row open. A past one closes it. Task 5.
- **A truncated FIRDS file** that would close 20 of 100 open rows aborts with nothing written. Task 6 and Task 8.

---

### Task 1: Identifier table and snapshot

**Files:**
- Create: `internal/migrations/008_identifiers.sql`, `internal/core/domain/identifier.go`
- Modify: `internal/adapter/postgres/entity.go`, `internal/core/domain/entity.go`, `docs/kb/change-feed.md`
- Test: `internal/migrations/migrations_test.go`, `internal/adapter/postgres/change_test.go`, `internal/adapter/postgres/entity_test.go`

**Interfaces:**
- Produces, SQL: the three tables and indexes exactly as in the spec's Schema changes. `entity_change` replaced, adding `'identifiers'`, a jsonb array of `{scheme, value, scope, validFrom, validTo}` ordered by scheme, value, scope, valid_from, `'[]'` when none.
- Produces, Go: `domain.Identifier{Scheme, Value, Scope string; ValidFrom, ValidTo *time.Time}` with JSON names `scheme`, `value`, `scope`, `validFrom`, `validTo`. Constants `domain.SchemeISIN = "isin"`, `SchemeLEI = "lei"`, `SchemeOrgNumber = "org_number"`, `SourceFIRDS = "firds"`, `SourceGLEIF = "gleif"`. `PublicEntity.Identifiers []Identifier \`json:"identifiers"\``, never nil.

- [ ] **Step 1: Write the failing tests.**
  - `TestIdentifierOpenUnique`: a second open `isin`, `SE0000115446`, `XSTO` row fails. The same with `valid_to` set succeeds.
  - `TestEntitySnapshotListsIdentifiers`: an entity with a `lei` and two `isin` rows snapshots them in order, and an entity with none gives `"identifiers": []`.
  - `TestPublicEntityIdentifiers`: `GetPublic` and `ListPublic` return current and closed rows, ordered, and `[]` for an entity without.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/migrations ./internal/adapter/postgres -run 'Identifier|Snapshot'`. Expected: FAIL.
- [ ] **Step 3: Write the migration, the domain type and the `identifiers` column in `publicEntityQuery` and `scanPublicEntity`.**
- [ ] **Step 4: Run the same command.** Expected: PASS. Then `env -u TEST_POSTGRES_CONN go test ./...` passes.
- [ ] **Step 5: Add `identifiers` to the entity row of the kinds table in `docs/kb/change-feed.md`.**
- [ ] **Step 6: Commit** `Add entity identifiers table and snapshot`.

### Task 2: Look up entities by identifier

**Files:**
- Modify: `internal/core/domain/entity.go`, `internal/adapter/postgres/entity.go`, `internal/core/service/entities/route.go`
- Test: `internal/core/service/entities/route_test.go`, `internal/adapter/postgres/entity_test.go`

**Interfaces:**
- Consumes: Task 1's table and `domain.Identifier`.
- Produces: `EntityFilter.IdentifierScheme`, `EntityFilter.IdentifierValue string` and `EntityFilter.At *time.Time`. `ListPublic` keeps entities with an identifier of that scheme and value valid at `At`, or now when nil. Scope is not matched.

- [ ] **Step 1: Write the failing tests.**
  - Route: `identifier=isin` with no colon, `identifier=:x`, `identifier=isin:` and `at=yesterday` each answer 400. `at` without `identifier` answers 200 with the unfiltered list.
  - Store `TestListPublicByIdentifier`: Nokia with `isin` `FI0009000681` on `XHEL` and `XSTO` is found once. A row closed at 2025-06-01 matches with `at=2025-01-01T00:00:00Z` and not without `at`. A row with `valid_from` tomorrow does not match without `at`.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/core/service/entities ./internal/adapter/postgres -run 'Identifier'`. Expected: FAIL.
- [ ] **Step 3: Parse `identifier` by its first colon and `at` as RFC 3339 in `listEntities`. Add the `EXISTS` filter to `ListPublic`.**
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `Look up entities by identifier`.

### Task 3: Rank prompt keys by strength before status

**Files:**
- Modify: `internal/adapter/postgres/entity.go` `PromptKeys`
- Test: `internal/adapter/postgres/entity_test.go`

- [ ] **Step 1: Write `TestPromptKeysStrengthBeforeStatus`:** a proposed entity with 2 relevant links in 30 days comes before an active entity with none. A focused entity still comes first. Equal strength keeps active before proposed.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/adapter/postgres -run PromptKeys`. Expected: FAIL.
- [ ] **Step 3: Order by `focus DESC`, strength `DESC`, `status <> 'active'`, `key`.**
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `Rank prompt keys by strength before status`.

### Task 4: Merges move identifiers

**Files:**
- Modify: `internal/adapter/postgres/entity.go` `MergeEntities`
- Test: `internal/adapter/postgres/entity_test.go`

- [ ] **Step 1: Write `TestMergeMovesIdentifiers`:** `from` has an open `lei` and an `isin`, and a closed `isin`. `to` already has the same open `isin`. After the merge `to` has the `lei`, one open copy of the shared `isin` and the closed row. The feed's `entity updated` for `to` lists them.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/adapter/postgres -run MergeMovesIdentifiers`. Expected: FAIL.
- [ ] **Step 3: Before the `from` delete, move rows with `UPDATE ... SET entity = to`, skipping open rows already open on `to`.** The delete cascades the skipped ones away. The `to` snapshot is built at commit, so it sees the moved rows.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `Move identifiers in entity merges`.

### Task 5: Apply a company

**Files:**
- Create: `internal/adapter/postgres/identifier.go`, `internal/core/domain/company.go`
- Test: `internal/adapter/postgres/identifier_test.go`, `internal/core/domain/company_test.go`

**Interfaces:**
- Consumes: Task 1. `discovery.TagKey` from `internal/adapter/search/keywords.go` for keys. `lockEntity`, `saveTerm`, `record` in the postgres package.
- Produces, domain:
  - `Listing{ISIN, Venue, Name, LEI string; FirstTrade time.Time; Terminated *time.Time}`.
  - `Issuer{LEI, LegalName, Lang, OrgNumber, Jurisdiction string}`.
  - `Company{Issuer Issuer; Listings []Listing}`.
  - `ShortName(legal string) string`: title cases an all upper case name, except words of 3 letters or fewer, then strips a leading or trailing legal form from the spec's list, case insensitive.
  - `Outcome` string constants `OutcomeCreated`, `OutcomeUpdated`, `OutcomeUnchanged`.
- Produces, store: `NewIdentifierStore(db) IdentifierStore`. `(s *IdentifierStore) ApplyCompany(ctx, c domain.Company, published, now time.Time) (domain.Outcome, error)`.

- [ ] **Step 1: Write `TestShortName`:** `Volvo Car AB` gives `Volvo Car`. `EQUINOR ASA` gives `Equinor`. `SAS AB` gives `SAS`. `Nokia Oyj` gives `Nokia`. `AB Volvo` gives `Volvo`. `Investor AB (publ)` gives `Investor`. `Better Collective A/S` gives `Better Collective`.
- [ ] **Step 2: Write the store tests,** each on `dbtest.New`:
  - `TestApplyCreates`: an unknown company creates `volvo_car`, active, enabled, kind company, name `Volvo Car`. It gets terms `Volvo Car` and `Volvo Car AB` under `sv`, one `isin` row per listing with `valid_from` = `FirstTrade`, a `lei` row and an `org_number` row scoped `SE`. It records `entity created`. Outcome created.
  - `TestApplyIsIdempotent`: applying the same company twice gives outcome unchanged, no new rows and no new change.
  - `TestApplyMatchOrder`: an entity holding the LEI wins over a name match. An entity holding one of the ISINs wins over a name match.
  - `TestApplyExactNameMatch`: a proposed company entity `volvo_cars` with term `Volvo Car` gets the identifiers, becomes active, keeps its key and name. A disabled match stays disabled.
  - `TestApplyAmbiguousNameCreates`: two company entities with term `Volvo Car` give a new entity. An entity of kind `product` named `Volvo Car` is ignored.
  - `TestApplyKeyTaken`: an entity `volvo_car` of kind `concept` exists, so the new key is `volvo_car_se`. If that is taken too, `volvo_car_se_2`.
  - `TestApplyTermination`: a listing with `Terminated` before `now` opens closed at that time. A later run with `Terminated` set closes the open row. `Terminated` after `now` leaves it open.
  - `TestApplyFutureListing`: `FirstTrade` after `now` stores the row open with that `valid_from`.
  - `TestApplyOrgNumberChange`: a new org number closes the old row at `published` and opens the new one.
  - `TestApplyMovesISIN`: an open `isin` row on another entity closes at `published` and opens on this one. Both entities record `entity updated`.
  - `TestApplyNewLegalNameAddsTerms`: a new legal name adds terms, keeps the old ones, and does not change key or name.
  - `TestApplyLangFallback`: legal name language `fi` saves terms under `en`.
- [ ] **Step 3: Run** `env -u TEST_POSTGRES_CONN go test ./internal/core/domain ./internal/adapter/postgres -run 'ShortName|Apply'`. Expected: FAIL.
- [ ] **Step 4: Implement `ShortName` and `ApplyCompany`.** One transaction. Match per the spec's order, then `lockEntity`, then write. Count a change only when a row or status changed.
- [ ] **Step 5: Run the same command.** Expected: PASS.
- [ ] **Step 6: Commit** `ShortName` and `ApplyCompany` separately: `Derive company short names`, then `Apply a listed company to its entity`.

### Task 6: Close missing listings and record imports

**Files:**
- Modify: `internal/adapter/postgres/identifier.go`, `internal/core/domain/company.go`
- Test: `internal/adapter/postgres/identifier_test.go`

**Interfaces:**
- Produces: `domain.ListingKey{ISIN, Venue string}`. `domain.IdentifierImport{Publication string; PublishedOn time.Time; Companies, Created, Updated, Closed int; FinishedAt time.Time}` with camelCase JSON. `identifier_imports` has the spec's `published_on DATE` column.
- `(s *IdentifierStore) Closing(ctx, kept []domain.ListingKey) (closing, open int, err error)`: open `firds` `isin` rows not in `kept`, and all open `firds` `isin` rows.
- `(s *IdentifierStore) CloseMissing(ctx, kept []domain.ListingKey, published time.Time) (int, error)`: one transaction per entity, `entity updated` each.
- `(s *IdentifierStore) FinishImport(ctx, imp domain.IdentifierImport) error`.
- `(s *IdentifierStore) LastImport(ctx) (*domain.IdentifierImport, error)`: newest by `published_on`, nil when none.

- [ ] **Step 1: Write the failing tests.**
  - `TestClosingCounts`: 3 open `firds` rows, `kept` has 2, gives closing 1 and open 3. `gleif` rows and closed rows are not counted.
  - `TestCloseMissing`: the missing row gets `valid_to` = `published`, the entity records one `entity updated`, the `lei` row stays open. A kept row stays open.
  - `TestImportRecord`: `LastImport` is nil on an empty table. After `FinishImport` of 2018-01-06 then 2018-02-03, it returns 2018-02-03.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/adapter/postgres -run 'Closing|CloseMissing|ImportRecord'`. Expected: FAIL.
- [ ] **Step 3: Implement.** Pass `kept` as two parallel arrays to `unnest`.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `Close missing listings and record imports`.

### Task 7: FIRDS and GLEIF clients

**Files:**
- Create: `internal/adapter/firds/firds.go`, `internal/adapter/gleif/gleif.go`, `internal/adapter/firds/testdata/fulins_e.xml`
- Test: `internal/adapter/firds/firds_test.go`, `internal/adapter/gleif/gleif_test.go`

**Interfaces:**
- Produces, firds:
  - `firds.Venues` holding the 16 Nordic MICs.
  - `firds.Publication{Date time.Time; Files []File}` and `File{Name, URL, Checksum string}`.
  - `firds.Client{BaseURL string; HTTP *http.Client; Calls *slog.Logger}`. `(c Client) Publications(ctx, from, to time.Time) ([]Publication, error)` queries `/solr/esma_registers_firds_files/select` with `q=file_name:FULINS_E*`, a `publication_date` range, `wt=json`, paged by year, and groups files by date, oldest first. A publication's name is `FULINS_E_<yyyymmdd>`.
  - `(c Client) Listings(ctx, p Publication) ([]domain.Listing, error)` downloads each file to a temp file, checks the md5 against `checksum`, and calls `Parse`.
  - `firds.Parse(r io.Reader, venues []string) ([]domain.Listing, error)` streams `RefData` elements with `xml.Decoder` and keeps the spec's filter.
- Produces, gleif: `gleif.Client{BaseURL string; HTTP *http.Client; Calls *slog.Logger}`. `(c Client) Issuers(ctx, leis []string) (map[string]domain.Issuer, error)` calls `/api/v1/lei-records?filter[lei]=<comma list>&page[size]=100` in batches of 100. It reads `entity.legalName.name`, `.language`, `entity.registeredAs` and `entity.jurisdiction`.

- [ ] **Step 1: Write the fixture.** Six `RefData` records in the FIRDS shape seen in the spec. Volvo B on `XSTO` with `IssrReq` true. Volvo B on `DUSD` with `IssrReq` false. Volvo B on `MSTO` with `IssrReq` true. A fund `CI...` on `XSTO`. A terminated share on `SSME` with `TermntnDt`. Nokia on `XHEL` and `XSTO`. Add `testdata/fulins_e_2018.xml` with one `XSTO` share under the `DRAFT13auth.017.001.01` namespace and `FrstTradDt` `2016-07-22T00:00:00`.
- [ ] **Step 2: Write the failing tests.**
  - `TestParse`: gives Volvo B on `XSTO`, the terminated share with `Terminated`, Nokia twice, and nothing else.
  - `TestParse2018`: the old file parses to one listing with `FirstTrade` 2016-07-22 00:00 UTC.
  - `TestPublications`: an `httptest` solr answer with files on two dates gives two publications, oldest first, each with its files sorted by name.
  - `TestListingsChecksum`: a served zip whose md5 differs from `checksum` errors.
  - `TestIssuers`: 150 LEIs make two requests, of 100 and 50. Fields map as above. A LEI missing from the answer is missing from the map.
  - `TestIssuersError`: a 500 answer errors.
- [ ] **Step 3: Run** `go test ./internal/adapter/firds ./internal/adapter/gleif`. Expected: FAIL.
- [ ] **Step 4: Implement.** Check GLEIF's page size limit and adjust the batch if 100 is refused.
- [ ] **Step 5: Run the same command.** Expected: PASS.
- [ ] **Step 6: Commit** each client by itself: `Read listings from FIRDS`, then `Read issuers from GLEIF`.

### Task 8: The import job

**Files:**
- Create: `internal/core/service/identifiers/job.go`
- Modify: `cmd/main.go`, `docs/kb/entities.md`, `docs/kb/roadmap.md`
- Test: `internal/core/service/identifiers/job_test.go`

**Interfaces:**
- Consumes: Task 5, Task 6 and Task 7.
- Produces: `identifiers.Job{Files FileSource; Issuers IssuerSource; Store Store; Now func() time.Time; Log *slog.Logger}` with small interfaces for each dependency. `FileSource` has `Publications` and `Listings` from Task 7.
- `due(all []firds.Publication, last *domain.IdentifierImport) []firds.Publication`: with `last` nil, the first publication of each month from 2018-01 plus the newest. Otherwise those dated after `last.PublishedOn`. Oldest first, no duplicates. `(j Job) RunOnce(ctx) error`. `(j Job) Run(ctx)` ticks with `schedule.Always.Tick(ctx, 24*time.Hour)` and logs errors, like `logs.Prune`.

- [ ] **Step 1: Write the failing tests** with fakes for each interface.
  - `TestDueBackfill`: weekly publications from 2018-01-06 to 2018-03-31 with no import give 2018-01-06, 2018-02-03, 2018-03-03 and 2018-03-31.
  - `TestDueAfterImport`: with the last import on 2026-11-21, publications on 2026-11-21 and 2026-11-28 give only 2026-11-28.
  - `TestRunOnceNothingDue`: no due publication means no download and no writes.
  - `TestRunOnceOldestFirst`: two due publications import in date order. A failure on the first stops the tick before the second.
  - `TestRunOnceGroupsByLEI`: three listings for two LEIs make two `ApplyCompany` calls, with every listing of the LEI.
  - `TestRunOnceSkipsMissingIssuer`: a LEI absent from `Issuers` is not applied and is logged. `kept` still holds its listings, so they are not closed.
  - `TestRunOnceCloseGuard`: `Closing` returning 20 of 100 aborts before any `ApplyCompany`, and `FinishImport` is not called. 5 of 100 proceeds.
  - `TestRunOnceRecordsCounts`: `FinishImport` gets the publication name and the created, updated and closed counts.
  - `TestRunOnceFailureNotRecorded`: an `ApplyCompany` error stops the run without `FinishImport`.
- [ ] **Step 2: Run** `go test ./internal/core/service/identifiers`. Expected: FAIL.
- [ ] **Step 3: Implement `RunOnce` in the spec's order:** publications since 2018-01-01, last import, due, then per publication: listings, group, issuers, close guard, apply, close missing, finish. A guard ratio above `0.05` aborts. With no open rows, the guard passes.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Wire it in `cmd/main.go`** as a `g.Go` worker. The FIRDS base URL is `https://registers.esma.europa.eu` for the list and the download links come from the list. GLEIF is `https://api.gleif.org`. Both use the `calls` logger. `go build ./...` passes.
- [ ] **Step 6: Document** identifiers, the job, matching and the API in `docs/kb/entities.md`. Name ESMA and GLEIF as the sources there. Mark step 5 built and answer the source question in `docs/kb/roadmap.md`.
- [ ] **Step 7: Commit** the job, the wiring and the docs separately.

### Task 9: Admin API

**Files:**
- Modify: `internal/core/domain/admin.go`, `internal/adapter/postgres/entity.go`, `internal/adapter/postgres/identifier.go`, `internal/core/service/admin/entities.go`, `internal/core/service/admin/route.go`
- Test: `internal/core/service/admin/entities_test.go`, `internal/adapter/postgres/identifier_test.go`

**Interfaces:**
- Produces: `AdminEntity.Identifiers []AdminIdentifier`, where `AdminIdentifier` is `Identifier` plus `Source`. `EntityPage.LastImport *IdentifierImport \`json:"lastImport"\``.
- `domain.MergeSuggestion{From, FromName, To, ToName string}`. `(s *IdentifierStore) Suggestions(ctx) ([]domain.MergeSuggestion, error)` and `Dismiss(ctx, a, b string) error`, storing the pair sorted.
- Routes `GET /admin/entity-suggestions` and `POST /admin/entity-suggestions/dismiss` with body `{"a","b"}`, answering 204, 400 or 404.

- [ ] **Step 1: Write the failing tests.**
  - `TestSuggestions`: `volvo_car` with an open `lei` and `volvo_cars` of kind company with no `lei` give one pair, `From` `volvo_car`. A product entity `volvo_penta` gives none. Two entities that both have a `lei` give none. A dismissed pair, in either order, gives none.
  - Admin route: dismiss with an unknown key gives 404, with the same key twice gives 400. `GET /admin/entities/{key}` lists identifiers with `source`. `GET /admin/entities` carries `lastImport`, null before any import.
- [ ] **Step 2: Run** `env -u TEST_POSTGRES_CONN go test ./internal/adapter/postgres ./internal/core/service/admin -run 'Suggestion|Dismiss|Identifier|LastImport'`. Expected: FAIL.
- [ ] **Step 3: Implement.** First word compares `lower(split_part(name, ' ', 1))`.
- [ ] **Step 4: Run the same command.** Expected: PASS.
- [ ] **Step 5: Commit** `Show identifiers and merge suggestions in the admin API`.

### Task 10: Admin pages

**Files:**
- Modify: `admin/src/lib/types.ts`, `admin/src/lib/api.ts`, `admin/src/routes/(app)/entities/+page.svelte`, `admin/src/routes/(app)/entities/+page.ts`, `admin/src/routes/(app)/entities/[key]/+page.svelte`

**Interfaces:**
- Consumes: Task 9's routes and fields.

- [ ] **Step 1: Add the types and API calls.**
- [ ] **Step 2: The entity page lists identifiers in a table:** scheme, value, scope, from, to and source. Closed rows look muted.
- [ ] **Step 3: The entities list shows the last import** with its date and counts, and a Suggested merges section. Each pair has Merge, which posts `from` and `to` to the existing merge route, and Dismiss. Both reload the list.
- [ ] **Step 4: Run** `pnpm -C admin check` and `pnpm -C admin build`. Expected: no errors. Open the pages in the browser preview against a seeded local api and check both sections render.
- [ ] **Step 5: Commit** `Show identifiers and merge suggestions in the admin`.
