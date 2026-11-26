# Backfill

**Status:** done
**Related:** [source-lifecycle](source-lifecycle.md), [architecture](architecture.md), [extraction](extraction.md)

## Summary

A feed shows only a source's newest posts. Backfill reads a source's history once, through strategies its adapter supports. It runs when a source is created, when a proposed source is approved, and when the Backfill button is pressed.

## Current state

- [port/fetcher.go](../../internal/core/port/fetcher.go) defines `Backfiller`, a `Fetcher` that can also read a source's history. Both stream raw posts.
- [rss.go](../../internal/adapter/fetcher/rss.go) backfills through the WordPress REST API in [wordpress.go](../../internal/adapter/fetcher/wordpress.go).
- [paging.go](../../internal/adapter/fetcher/paging.go) backfills page sources: WordPress, `rel="next"`, URL patterns, then a learned pagination rule.
- [pages.go](../../internal/adapter/extract/html/pages.go) learns the pagination rule per domain, like the link rule.
- [ruled.go](../../internal/core/service/source/ruled.go) backfills a domain's page sources when its links or pages rule is saved.
- [sourced.go](../../internal/core/service/source/sourced.go) gives every `Backfiller` its own lane and routes backfills to it.
- [route.go](../../internal/core/service/source/route.go) serves `POST /admin/sources/{id}/backfill`.
- [lang.go](../../internal/core/service/source/lang.go) sets each post's language from its content when that is clearly Swedish or English.

## Design

1. `POST /admin/sources` queues a backfill after inserting a source. Approving a proposed source through `POST /admin/sources/{id}/review` does too. Both are in [admin/sources.go](../../internal/core/service/admin/sources.go), and a full queue only logs a warning there.
2. The admin's Backfill button calls `POST /admin/sources/{id}/backfill`. It sends an enabled, active source on the backfill channel without blocking. It answers `202`, `409` for a disabled or inactive source, or `503` when the queue is full.
3. A backfill route sends the source to its adapter's backfill lane. An adapter that is no `Backfiller` logs `no backfill strategy`.
4. The rss adapter reads the WordPress REST API. A site without one means `no archive`, logged at info.
5. The WordPress strategy runs only for the site root or its main feed, since `wp/v2/posts` lists every post on the site. It finds the REST API through the `Link` header or `<link>` tag, with the shared pacer. A failed detection, such as a closed API answering 401 or 404, counts as no API.
6. It pages through `wp/v2/posts`, 20 posts per request, newest first, and sends each post as soon as it is read. Each post takes the language of the page or feed the API was found on. Later the pipeline's `SetLang` overrides it when the content is clearly Swedish or English.
7. The adapter only streams posts. The shared pipeline claims each url, which skips stored posts, and fetches every article page through the pacer.

**Page sources**

8. A page source on the site root tries WordPress first. Each API post keeps only its link and language, and is fetched like any listing link.
9. Otherwise it fetches the listing and reads its article links through the domain's `links` rule. Without one there is no archive yet.
10. It picks the first pager that finds page 2: `<link rel="next">` or `<a rel="next">`, then `/page/2/`, `?page=2`, `?paged=2` and `?p=2`, then the domain's `pages` rule. A pattern counts only when its page 2 shows a link page 1 did not. Without any pager there is no archive.
11. It reads page after page and sends each new link at once. It stops on an error status, a page with no new links, no next url, or a url already read.
12. A missing `pages` rule is learned off-peak in the background. One goroutine per domain waits for off-peak and a free generation slot. A template rule keeps the listing it was learned on and applies only from there. The prompt lists the page's same-host link and button candidates with their classes, `rel`, `aria-label` and text, since the skeleton keeps none of those. A rule passes when page 2 has at least 5 article links and at least half are new. A `next` rule must also move on to page 3.
13. Saving a `links` or `pages` rule sends the domain id. Its enabled, active page sources then backfill, so a new page source backfills once its rules exist.

Rules:

- Plain HTTP only. No headless browser and no JavaScript. Infinite scroll is covered when the next batch has a url in the page.
- Backfill keeps no state. A rerun starts from the first page and skips stored posts.
- Backfills never pass `sourceStream`, so they never pause a source's rate.
- Each adapter's backfill lane reads sources with its own workers. A long archive never holds up live sources.
- Posts dated more than 7 days back start no event search. They still join a recent search for the same event.
- API requests log as type `wordpress`.

## Schema changes

None. `backfilled_at` and `summary_pending` from the first design are gone.

## Defaults

| Parameter                      | Value | Why                                                    |
| ------------------------------ | ----- | ------------------------------------------------------ |
| Posts per API request          | 20    | `wordpressPageSize`. Full content fits well under the 5 MB body cap. |
| Gap between requests to a host | 5 s   | `DomainPace`, shared by live fetches and backfills.    |
| Backfill queue                 | 16    | `BackfillQueue`. A full queue answers `503`.           |
| Rule event queue               | 16    | `RuledQueue`. A full queue drops the event.            |
| Pagination candidates          | 80    | `maxCandidates`. Enough for any pager, small enough for one prompt. |
| New links on page 2            | half, at least 5 | `minLinks` is 5. Half new shows the pager moved on. |
| Content language share         | 5%    | `minStopwordShare`. Below it the declared language stays. |

## Open questions

- Strategies for other platforms, like Ghost, Substack or RFC 5005 feed paging.
