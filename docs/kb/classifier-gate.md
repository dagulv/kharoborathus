# Classifier gate

**Status:** designed
**Related:** [quality-gate](quality-gate.md), [trust-model](trust-model.md), [tag-lifecycle](tag-lifecycle.md), [discovered-ingest](discovered-ingest.md), [source-lifecycle](source-lifecycle.md)

## Summary

A shadow gate would score trusted posts against their source's topics and flag sources that drift. It is not built. The hard gate for discovered content became the step 1 quality check.

## Current state

- The hard gate is replaced. Discovered links run the same `checkQuality` as sourced posts, see [discovered.go](../../internal/core/service/source/discovered.go). It asks only the `article` question, with no tag requirement. See [quality-gate](quality-gate.md).
- `sources.status` takes `proposed`, `active` or `flagged`, in [001_init.sql](../../internal/migrations/001_init.sql).
- The admin sources page lists enabled flagged sources. `ReviewSource` in [source.go](../../internal/adapter/postgres/source.go) handles the review.
- Only enabled, active sources are scraped and trusted. A flagged source is neither, so it stops running until you review it.
- Not built: anything that sets `flagged`, a stored gate result per post, target tags per source, gate tags and the pass rate. `tag_checked`, `tags.gate`, `sources.target_tags`, `sources.flagged_at` and `sources.reviewed_at` do not exist.

## Design

**Shadow gate for trusted content.** Not built.

1. A trusted post passes if it gets one of its source's target tags.
2. The result is stored and never rejects the post. A failed classification stores no result.
3. A source whose pass rate over its last 50 checked posts drops below 70% gets `status = 'flagged'`. A source with fewer checked posts is never flagged.

**Review.** Built.

1. The admin lists flagged sources that are enabled and not deleted.
2. Keeping one sets it `enabled` and `active`.
3. Disabling one keeps the flag, so it is reviewed again before it runs.

## Schema changes

`sources.status` with `flagged` is in [001_init.sql](../../internal/migrations/001_init.sql). The shadow gate adds nothing yet.

## Defaults

None in code. The design's 50-post window and 70% floor are not built.

## Open questions

- Where the gate result lives, now that `tag_checked` is gone.
- Whether sources get target tags, or the gate uses a source's own tag history.
- Whether a high rejection rate in the quality check should flag a source instead.
