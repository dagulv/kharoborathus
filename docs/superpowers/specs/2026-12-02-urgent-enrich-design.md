# Urgent enrich

## Intent

Consumers need time-sensitive articles within minutes of fetch, at any hour. A market add-on is the first: Nordic interim reports come out around 07:00 to 08:00 Stockholm time, and the articles about them must reach the feed before the market opens.

Today they cannot. Enrich calls DeepSeek, and it only does so off peak. The closed windows are weekdays 01:00 to 04:00 and 06:00 to 10:00 UTC. An article fetched at 06:30 UTC waits until 10:00 UTC, and the catch-up then drains the backlog at 20 a minute. Peak calls cost exactly twice the off-peak price.

This design lets urgent posts skip the wait. Jev scores urgency in the call step 1 already makes, and enrich calls DeepSeek at peak for posts that score high, under a daily cap. Everything else still waits for off peak.

It is a general capability. The urgency question is about news in general, not markets.

## Goals

- A post Jev scores urgent is enriched as soon as it is accepted, at any hour.
- At peak, a post that is not urgent waits as today.
- The number of peak enrich calls per day has a cap.
- An urgent post that misses the live queue is still enriched at peak, by a catch-up that runs while the window is closed.
- Every peak call is visible: which post, its score, and that it ran at peak.

## Non-goals

- Exposing the urgency score on posts or in the change feed. It can be added later if a consumer asks.
- Running other DeepSeek uses at peak, such as learning extraction rules. They keep waiting.
- Fetching sources more often. Fetch latency is the source's `rate` and stays as it is.
- A latency target in seconds. The aim is minutes.

## Anti-goals

- An unbounded peak bill. The cap holds even if Jev flags everything.
- A quality-check failure or a Jev outage that rejects a post. A Jev error leaves the post pending, as today. A missing urgency answer is such an error, since Jev fails the whole request when any answer is missing.
- A question tied to markets, companies or prices.

## Approaches

- **A. Score in step 1's Jev call. Picked.** Add an `urgent` question to the article question, in the same request. The score is stored on the raw post, and enrich reads it. No extra call, and every post has a score.
- **B. Score at enrich time, only during peak.** A separate Jev call when the window is closed. Fewer questions asked, but one more request on the hot path, and posts accepted off peak have no score.
- **C. Pay peak for every post.** Simplest, about a fifth to a third more enrich spend. Not picked by the user.

## Design

### Urgency question

Asked in the same `Noul` call as `article`, in `isArticle` in `internal/core/service/source/quality.go`, which becomes a function returning both scores.

- Instructions: "Is this news a reader would need within the hour: a new event, decision, result or announcement, published while it is still unfolding?"
- True: "A fresh report of something that just happened or was just announced."
- False: "Analysis, opinion, background, guides, features, or coverage of something days old."

The question runs on title and markdown like `article`. It changes nothing about acceptance: a post is accepted or rejected on `article` alone.

### Storage

Migration `006_urgency.sql`:

```sql
ALTER TABLE raw_posts ADD COLUMN urgency REAL;
ALTER TABLE raw_posts ADD COLUMN rushed_at TIMESTAMPTZ;
CREATE INDEX raw_posts_rushed_at_idx ON raw_posts (rushed_at) WHERE rushed_at IS NOT NULL;
```

- `urgency` is Jev's score, NULL when the check did not run: no Jev, a manual override or a duplicate.
- `domain.RawPost` gains `Urgency *float64`. The quality step sets it, and it is saved with the status in the same write.
- `rushed_at` is set when enrich claims a peak slot for the post. It means attempted at peak, not succeeded.
- `Reclaim` clears both, since a resync checks the post again.
- The quality step row in `logs` also records the urgency score and the threshold.

### Enrich

1. If the schedule is open, enrich runs as today.
2. If it is closed, the post is urgent when `urgency` is at or above the threshold and `fetched_at` is within the last 6 hours. A post that is not urgent is left alone, as today.
3. An urgent post runs Jev's tag scoring as usual. Then, just before the DeepSeek call, it claims a slot under the cap and calls DeepSeek at peak. Claiming after Jev keeps a Jev outage from using up a slot.
4. When no slot is left, the post waits for off peak. The enrich step row records `cap reached`.

Claiming a slot: in one statement, set `rushed_at = now()` on the raw post only if fewer than the cap of raw posts have `rushed_at` in the current UTC day. A post already rushed keeps its slot when enrich retries it, so it is never counted twice. A rushed post that fails retries like any failed post, at peak through its slot or off peak.

The DeepSeek adapter refuses every call at peak today. `port.Request` gains `Peak bool`. With it set, the adapter skips its peak gate for that request. Only enrich sets it, and only after a slot was granted.

### Peak catch-up

The existing catch-up ticks only while the schedule is open. A second catch-up ticks every minute while it is closed. `schedule.Schedule` has no tick for closed time yet, so one is added, and it must respect the `Open` holiday function. The catch-up takes accepted raw posts that are not yet enriched, urgent by the rule above, older than the live gap. Posts with the fewest retries come first, then the newest. Once the day's slots are gone, it lists only posts that already hold one. It enriches them through the same path, so the cap applies.

### Visibility

The enrich step row gains `peak: true` and `urgency` in its output when the call ran at peak. DeepSeek request rows already go to `logs` with the raw post id.

## Calls made without asking

- The threshold is 0.8, the value the article and tag checks use.
- The cap is 200 peak slots per UTC day, one per post. Retries of a post reuse its slot. At about 8,000 input and 1,000 output tokens per call, that is about one dollar a day at V4 Flash peak prices.
- The cap counts `rushed_at` per UTC day, not per closed window.
- Peak catch-up takes the urgent posts with the fewest retries first, then the newest. An outage then cannot use up one post's retries in minutes.
- The score is stored on the raw post, not on the post.
- Only posts fetched within the last 6 hours can be urgent. A post accepted late, after a Jev outage or a backlog, waits for off peak and does not use up the cap.
- The slot is claimed after Jev's tag scoring, right before DeepSeek.
- A denied slot is recorded on the enrich step row as `cap reached`.
- A resync clears `urgency` and `rushed_at`.

## Left to the builder

- How `isArticle` returns two scores, and its new name.
- Where the slot claim lives: `RawPostStore` is the natural place.
- Test layout. DB tests run on the embedded Postgres.

## Defaults

| Parameter | Value | Why |
|---|---|---|
| Urgency threshold | 0.8 | Same as the article and tag checks. |
| Peak slots per UTC day | 200 | About a dollar a day at peak prices. |
| Peak catch-up | 20 a minute, 5-minute gap, fewest retries then newest | Same batch and gap as the off-peak catch-up. |
| Urgency age limit | 6 hours since `fetched_at` | Longer than the longest closed window, so a post fetched at its start still counts. |

## Open questions

- The add-on may want the urgency score on posts. Add it to the post and its snapshot when it does.
