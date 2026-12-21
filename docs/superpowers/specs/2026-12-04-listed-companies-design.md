# Listed companies with identifiers

## Intent

Today an entity is a name with terms. Enrich links an article to an entity by key, alias or term. Nothing says which legal company or which share an entity is.

This design gives entities external identifiers: the codes other systems use for the same thing. A weekly job loads the companies listed on Nordic venues as entities, with their ISINs, venue, LEI and organization number. Consumers read the identifiers in the entities API, look an entity up by one, and follow identifier changes in the change feed.

The market add-on needs it to join articles with prices, ownership and disclosures, which key on ISIN or LEI, not names. It is step 5 in [roadmap](../../kb/roadmap.md) and requirement 1 of the add-on.

Identifiers are general. Any entity can carry any kind of identifier. Listed companies are only the first source that writes them.

## Goals

- A weekly job loads every share whose issuer asked for a listing on a Nordic venue, from ESMA FIRDS, and its issuer from GLEIF.
- A one-off backfill replays a monthly FIRDS file from January 2018, so listing history starts there and not at the first import.
- One entity per issuer LEI. Every share class of the company is listed on it.
- Each identifier has a validity range, and old identifiers stay as history.
- `GET /entities` and `GET /entities/{key}` return the identifiers.
- An entity can be looked up by an identifier, now or at a past time.
- Identifier changes reach the change feed as `entity updated`.
- A loaded company joins an existing entity on an exact, unique name match. Otherwise it gets a new entity, and the admin suggests likely duplicates to merge.

## Non-goals

- Tickers. FIRDS has none and the free sources that do are unofficial. The schema takes them later, see [roadmap](../../kb/roadmap.md) item 3, Wikidata ids.
- Venues outside the Nordics.
- Daily FIRDS delta files.
- History of legal names and organization numbers. GLEIF only serves current values.
- Listing history before 2018. FIRDS starts then.
- Using identifiers in linking to tell same-name companies apart. Requirement 1 lists it, but it is its own step.
- Editing identifiers by hand in the admin.
- Unlisted companies, bonds, funds and other instruments.

## Anti-goals

- A market-only table or columns on `entities` such as `isin`. It would narrow Kharoborathus to markets.
- Attaching one company's ISIN to another entity. A wrong identifier makes the add-on join the wrong prices without anyone noticing. A duplicate entity is the safer failure.
- Thousands of new entities with no posts crowding the enrich prompt.

## Approaches

Source:

- **A. ESMA FIRDS plus GLEIF. Picked.** Free and official. FIRDS gives ISIN, venue, issuer LEI and listing dates. GLEIF gives the legal name and organization number. No tickers.
- **B. Modular Finance data, MFN, Dataflow or Holdings.** Likely every identifier with tickers. Rejected: it ties a general system to an internal feed with unknown access and licence.
- **C. Wikidata alone.** Free with every identifier, but anyone can edit it and coverage is uneven.

Storage:

- **A. A table of identifier rows. Picked.** Indexed lookup, a unique open row per identifier, history as closed rows, and one UPDATE to move them in a merge.
- **B. A jsonb column on `entities`.** Lookup needs a GIN index, uniqueness across entities cannot be enforced, and every writer rewrites the whole array.

Cadence:

- **A. Weekly full file. Picked.** One code path, safe to rerun, and it heals a missed run. A new listing appears within a week.
- **B. Weekly full file plus daily deltas.** A day's lag, but the delta record kinds roughly double the import code. Nothing needs identifiers within a day.
- **C. Manual runs only.** Least code, but identifiers go stale.

Matching to existing entities:

- **A. Exact unique name match, otherwise a new entity and a merge suggestion. Picked.** Wrong attaches are rare, and most companies need no admin work.
- **B. Always a new entity, merged by hand.** Never wrong, but every company that already has posts is a duplicate until someone merges it.
- **C. Fuzzy matching.** Most matches, but a wrong guess is the anti-goal above.

## Design

### Identifiers

An identifier is a row on an entity:

| Field | Meaning |
|---|---|
| `scheme` | The kind of code: `isin`, `lei` or `org_number`. Later `ticker`, `wikidata` and others. |
| `value` | The code as the source writes it. ISIN and LEI in upper case. |
| `scope` | Where the code applies. The venue MIC for an `isin` listing, the country code for an `org_number`, empty for `lei`. |
| `valid_from` | When it started applying. NULL means unknown, treated as always. |
| `valid_to` | When it stopped applying. NULL means it still applies. |
| `source` | Who wrote it: `firds` or `gleif`. |

- An ISIN listed on two Nordic venues has two rows, one per venue. 18 shares are dual listed today, such as Nokia on Helsinki and Stockholm.
- A row is **open** when `valid_to` is NULL. A row is **closed** once `valid_to` is set. Closed rows are history and never change.
- One open row per `scheme`, `value` and `scope`. The job finds and updates rows by that key.
- An identifier is valid at time `t` when `valid_from` is NULL or at most `t`, and `valid_to` is NULL or after `t`.
- `valid_to` is only set to a time that has passed. A future termination date stays off the row until a run on or after that date. A future `valid_from`, an upcoming listing, is stored as is.

### Sources

**FIRDS.** ESMA publishes a full file of every instrument each Saturday. The equity part is `FULINS_E_<date>_<n>of<m>.zip`, about 12 MB zipped and 380 MB of XML in two parts today. The file list comes from `https://registers.esma.europa.eu/solr/esma_registers_firds_files/select` with `q=file_name:FULINS_E*` and a `publication_date` range. Each hit has a `download_link` and a `checksum`.

FIRDS has one `RefData` record per ISIN and venue. The job keeps a record when:

- `ClssfctnTp`, the CFI code, starts with `ES`, a share.
- `TradgVnRltdAttrbts/Id` is a Nordic venue from the list in Defaults.
- `TradgVnRltdAttrbts/IssrReq` is `true`, so the issuer asked for this listing. Without it, Volvo B also appears on dozens of European venues that trade it unasked.

From a kept record it reads `FinInstrmGnlAttrbts/Id` as the ISIN, `FullNm` as the share name, `Issr` as the issuer LEI, `FrstTradDt` as `valid_from` and `TermntnDt`, when present and past, as `valid_to`. That gives about 1,400 ISINs today, 843 of them Swedish.

**GLEIF.** `GET https://api.gleif.org/api/v1/lei-records?filter[lei]=<a>,<b>,...` returns many LEIs at once. From each record:

- `attributes.entity.legalName.name` and `.language`.
- `attributes.entity.registeredAs`, the organization number, for example `556810-8988` for Volvo Car AB.
- `attributes.entity.jurisdiction`, the country code, used as the `org_number` scope.

ESMA allows reuse when ESMA is named as the source. GLEIF data is CC0. The public docs name both sources.

### The job

It runs in the api process, like log pruning, and ticks once a day. Each tick imports every **due** publication, oldest first:

- With no import yet, the due publications are the first `FULINS_E` publication of each month from January 2018, then the newest one. That is the history backfill below.
- After that, the due publications are those newer than the newest import. In practice, the newest weekly file.

For each due publication:

1. Download its parts to a temp file, check the checksum, and stream the XML. Never hold a whole part in memory.
2. Group the kept records by issuer LEI.
3. Fetch the LEIs from GLEIF in batches. A LEI GLEIF does not return is skipped this run and logged. Its listings still count as kept, so they are not closed.
4. Check the close guard, as below.
5. Apply each company in its own transaction, as below.
6. Close the rows the file no longer has, as below.
7. Write the publication to `identifier_imports` with its date and counts.

A failed publication writes nothing to `identifier_imports` and stops the tick, so newer ones wait. The next tick retries it. Requests go through the `calls` logger, like other third-party calls.

### History backfill

ESMA still serves the weekly full files back to January 2018. Replaying them gives the history the first file alone cannot: shares delisted before the first import, and ISINs that moved between companies.

- One publication per month, the first of each month, from January 2018. About 107 publications of about 12 MB each. A weekly replay would be four times the downloads for little more precision.
- Each one runs through the same steps as a weekly import. A listing closes at the first replayed publication it is missing from, so a delisting date is precise to about a month. A record's own `TermntnDt`, when present, is exact.
- The close guard applies too. Monthly delistings are well under 5% of about 1,400 listings, so only a bad file trips it.
- Old files use the same element names under another namespace, `DRAFT13auth.017.001.01` in 2018 and `auth.017.001.02` today. Their dates lack a zone, such as `2016-07-22T00:00:00`. The parser matches local element names only, and reads a date without a zone as UTC.
- GLEIF serves inactive and retired LEIs, so delisted companies get their names and organization numbers. Those are today's values. GLEIF has no history of them.
- Progress is the `identifier_imports` table. A restart resumes at the oldest missing month.
- Entities are created and updated as the replay goes, so the change feed shows the history in replay order, at the time of the replay. The validity dates carry the real times.

### Applying a company

The company is one issuer LEI with its shares. The job finds its entity in this order:

1. An entity with an open `lei` row for this LEI.
2. An entity with an open `isin` row for one of its ISINs.
3. Exactly one entity of kind `company` with no open `lei` row whose name or a term, compared lowercased, equals the company's short name.
4. Otherwise it creates one.

The **short name** is the GLEIF legal name with the legal form removed: a leading or trailing `AB`, `AB (publ)`, `(publ)`, `ASA`, `AS`, `A/S`, `Oyj`, `Oy`, `Abp`, `hf.`, `plc`, `SE`, `N.V.` and `Ltd`. "Volvo Car AB" becomes "Volvo Car".

Step 3 considers enabled and disabled entities, proposed and active.

GLEIF writes many names in upper case, such as "EQUINOR ASA". A legal name that is entirely upper case is title cased word by word before use, except words of 3 letters or fewer, so "SAS AB" stays "SAS". The admin can rename an entity later.

A **created entity** gets:

- `key` normalized from the short name, like a tag key. If the key is taken, `_` plus the lowercase country code is added, then a number.
- `name` the short name, `kind` `company`, `status` `active`, `enabled` true and `focus` false.

Then, in the same transaction, with the entity locked as `lockEntity` does:

- A matched `proposed` entity becomes `active`, so the API shows it like a created one. A disabled entity stays disabled. The admin disabled it on purpose, and the API keeps hiding it.
- Save the short name and the full legal name as terms, under the legal name's language when it is `sv` or `en`, otherwise `en`. A run that sees a new legal name adds the new terms and keeps the old ones. The entity's `key` and `name` never change after creation. The admin owns them.
- Open an `isin` row per kept share and venue that has none. `valid_from` is `FrstTradDt`. A record with a past `TermntnDt` gets it as `valid_to`.
- An open `isin` row whose record now has a past `TermntnDt` gets it as `valid_to`.
- Open a `lei` row if there is none.
- Open an `org_number` row if there is none. If an open one has a different value, close it at the publication date and open the new one.
- An open `isin` row for one of these ISINs on another entity is closed at the publication date. That covers a share whose issuer LEI changed.
- Record `entity created` for a new entity, otherwise `entity updated` when any row changed.

### Closing rows

After every company is applied, each open `isin` row from `firds` whose ISIN and venue are not in the kept records gets `valid_to` set to the publication date, and its entity gets `entity updated`. One transaction per entity.

A short or badly parsed file would close hundreds of listings with false end dates, and closed rows never change. So before applying anything, the job counts the open `firds` rows the file would close. If that is more than 5% of them, it aborts the publication, logs an error and writes nothing. With no open rows, the guard passes. The next tick fails the same way until someone looks. A normal week delists a handful of shares.

A delisted company keeps its entity and its `lei` and `org_number` rows. Only its listings close.

### Matching and merges

- An entity that gained identifiers by an exact match keeps its key, name and posts.
- The admin entities list gets a **Suggested merges** section. A pair is suggested when an entity has an open `lei` row, the other is kind `company` with no open `lei` row, and their names share the first word after the legal form is removed. Volvo Car and Volvo Cars are one pair.
- Suggestions are computed on read. Each pair has Merge and Dismiss. Merge uses the existing merge with the loaded entity as `from` and the existing one as `to`, so the established key stays and the loaded key becomes an alias. Dismiss stores the pair so it is not suggested again.
- `MergeEntities` moves `from`'s identifier rows to `to`. A row whose `scheme`, `value` and `scope` is already open on `to` is dropped.
- The next import finds `to` through its `lei` row.

### Enrich prompt keys

`PromptKeys` orders by focus, then strength, then active before proposed, then key. Today active comes before strength. Without the change, about 1,400 new active companies with no posts would fill most of the 300 keys.

### Public API

- `GET /entities` and `GET /entities/{key}` gain `identifiers`, every row of the entity, current and past, never null. Each is `{ "scheme", "value", "scope", "validFrom", "validTo" }`. `source` stays internal. Ordered by scheme, value, scope, then `validFrom`.
- `GET /entities?identifier=<scheme>:<value>` keeps entities with that identifier. `scope` is not matched, so an ISIN finds its company on any venue.
- `at`, an RFC 3339 time, picks the identifiers valid at that time. Without it, `at` is now, so an upcoming listing does not match before it starts. A malformed `identifier` or `at` gives 400. `at` without `identifier` does nothing.
- Imported entities are active and enabled, so the existing public rules show them. Filters combine as today.

### Change feed

- `entity_change` gains `identifiers`, the same array as the API, so an identifier change is an `entity updated` change. No new kind.
- `change_data` does not change. The events design rewrites it, so this keeps the two migrations apart.
- On the first start after the migration, `Reconcile` sees every entity's snapshot differ and records one `entity updated` per entity. This happens once.

### Admin

- The entity page shows its identifiers read only, with validity and source.
- The entities list shows Suggested merges.
- The last import, its publication date and counts, shows on the entities list.

### Docs

`docs/kb/entities.md` covers identifiers, the job, matching and the API. `docs/kb/change-feed.md` lists `identifiers` in the entity snapshot. `docs/kb/roadmap.md` marks step 5 and records the source answer.

## Schema changes

A new migration, see Migration numbering:

```sql
CREATE TABLE entity_identifiers (
  entity TEXT NOT NULL REFERENCES entities (key) ON DELETE CASCADE,
  scheme TEXT NOT NULL,
  value TEXT NOT NULL,
  scope TEXT NOT NULL DEFAULT '',
  valid_from TIMESTAMPTZ,
  valid_to TIMESTAMPTZ,
  source TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX entity_identifiers_open_idx ON entity_identifiers (scheme, value, scope) WHERE valid_to IS NULL;
CREATE INDEX entity_identifiers_value_idx ON entity_identifiers (scheme, value);
CREATE INDEX entity_identifiers_entity_idx ON entity_identifiers (entity);

CREATE TABLE identifier_imports (
  publication TEXT PRIMARY KEY, -- FULINS_E_<yyyymmdd>
  published_on DATE NOT NULL,
  companies INT NOT NULL,
  created INT NOT NULL,
  updated INT NOT NULL,
  closed INT NOT NULL,
  finished_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE entity_merge_dismissals (
  a TEXT NOT NULL,
  b TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (a, b),
  CHECK (a < b)
);
```

Plus `CREATE OR REPLACE FUNCTION entity_change` with `identifiers`.

`entity_merge_dismissals` holds keys with no foreign key, so a merge or delete leaves no dangling suggestions to clean up.

### Migration numbering

The events design on `claude/events` claims `008_events.sql`. This one is `009_identifiers.sql` once events is in its base. Tern refuses a gap, so `009` cannot load without `008`. While this branch sits on `claude/relevance`, the file is `008_identifiers.sql` so tests run. Whichever of the two merges second renumbers its file before merging. The events migration does not touch `entity_change`, and this one does not touch `change_data`, so the order between them does not matter.

## Deploy and rollback

- The migration only adds tables and replaces `entity_change`. The old api keeps working.
- An old api merge deletes `from`'s identifiers by cascade. The next import restores them on `to` by ISIN. Avoid admin merges during the deploy, as before.
- The first start records one `entity updated` per entity through `Reconcile`.
- The first tick runs the backfill, about 107 publications. It creates about 1,400 entities plus the companies delisted since 2018, with their changes. Expect it to take hours. The api serves as usual meanwhile.
- A rollback leaves the tables unused.

## Calls made without asking

- Identifiers live in their own table, not jsonb on `entities`.
- Only shares whose issuer asked for the listing count, through `IssrReq`.
- A share listed on two Nordic venues has one row per venue.
- `lei` and `org_number` rows have no `valid_from`. GLEIF has no date for when an organization number began.
- The job runs in the api process and ticks daily, so it catches the Saturday file within a day.
- A LEI GLEIF does not return is skipped and retried next run.
- Imported entities are `active`, so the public API shows them without posts.
- Prompt keys rank strength before status.
- Name matching only considers kind `company` without a LEI, so a second listed company never steals one's identity.
- Merge suggestions use the first word, computed on read, with dismissals stored.
- Merge direction in suggestions keeps the established key.
- Lookup without `at` uses now.
- The admin shows identifiers read only.
- A future termination date waits off the row until it passes.
- A matched proposed entity becomes active. A matched disabled one stays disabled.
- New legal names add terms. Key and name never change after creation.
- All upper case GLEIF names are title cased, except words of 3 letters or fewer.
- A run that would close more than 5% of open listings aborts.
- The backfill replays one file a month, not every week, and keeps the close guard.
- The backfill and the weekly import are one code path, driven by which publications are due.

## Left to the builder

- The XML streaming code and the temp file handling.
- The GLEIF batch size. 100 LEIs a request is a starting point. Check the API's page size limit.
- Where the job lives: a new service package or the entities service.
- How the FIRDS file list is paged over nine years. The list endpoint caps rows per request.
- The exact legal form list, starting from the one above.
- Test layout. DB tests run on the embedded Postgres. The FIRDS and GLEIF clients take fixture files in tests.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Nordic venues | `XSTO`, `SSME`, `FNSE`, `XSAT`, `XNGM`, `NMTF`, `XHEL`, `FNFI`, `XCSE`, `DSME`, `FNDK`, `XOSL`, `XOAS`, `MERK`, `XICE`, `FNIS` | Main markets and growth markets of the Nordic exchanges, checked against ISO 10383. Nordic@Mid `DSTO` and auction `MSTO` are trading segments, not listings. |
| Share CFI prefix | `ES` | Shares, not funds or depositary receipts. |
| Job tick | 24 hours | The full file comes weekly, a daily tick catches it within a day. |
| Backfill start | January 2018 | The oldest FIRDS full file. |
| Backfill step | First publication of each month | A delisting date within a month, at a quarter of the weekly downloads. |
| GLEIF batch | 100 | Starting value, see Left to the builder. |
| Lookup default time | Now | Valid now, so upcoming listings wait. |
| Close guard | 5% of open `firds` rows | A normal week delists a handful. More means a bad file. |

## Open questions

- An exact match that is wrong has no fix in the admin. A detach needs a block list, or the next run matches again.
- Tickers, through Wikidata or another source.
- Whether depositary receipts such as Swedish SDRs count as listings. They have their own CFI codes and are left out now.
