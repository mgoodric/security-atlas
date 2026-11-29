# Issue #1846 — chromedp websocket-dial flake: closure check

[#1846](https://github.com/mgoodric/security-atlas/issues/1846) recorded four
Go integration failures on 2026-11-13 with one signature: a PDF export test
returned 500 because chromedp's exec allocator could not dial Chrome's
DevTools websocket.

```
chromedp run: could not dial "ws://127.0.0.1:<port>/devtools/browser/<id>": context deadline exceeded
```

The issue's plan was: merge #1842 (chromedp v0.23, pipe transport), then
close it if the integration surface stayed clean for 7 days. This log records
that check. No code changed.

`detection_tier_actual = integration` (the four CI shard failures) ·
`detection_tier_target = integration`.

## D1 — The fix is #1842's pipe transport, already on `main`

#1842 merged 2026-11-13T17:27:44Z. Every PDF renderer now goes through
`internal/pdfrender`, whose exec allocator uses v0.23's default
`--remote-debugging-pipe` transport (see
[`1767-chromedp-v023-migration-decisions.md`](1767-chromedp-v023-migration-decisions.md)
D2). With no websocket, the dial this failure happened in does not exist.
`main` is on chromedp v0.24.0, which keeps the same default:
`ExecAllocator.usesPipe` (`allocate.go`) picks the pipe unless a dialer,
keep-open, `remote-debugging-port` or `remote-debugging-address` is set.
Neither `allocatorOptions()` nor `DefaultExecAllocatorOptions` sets any of
these.

The harden-runner v2.20.0 → v2.22.4 bisect named in the issue as the
fallback was not run, because the signature did not come back.

## D2 — How "clean for 7 days" was measured

The measurement window ran from 2026-11-13 to 2026-11-28 (15 days), and
covered every `ci.yml` run in two sets:

- runs whose final conclusion is `failure` (122 runs);
- runs that passed only on a re-run (`attempt > 1`, 20 runs). A rerun-to-green
  flake does not show up as a failed run, so these had to be added.

For each of those 142 runs, every job with `conclusion = failure` across all
attempts was listed, and its full log was fetched and grepped for
`could not dial "ws://` or `devtools/browser`. The scan read 342 job logs
and none of the fetches failed.

The positive control was the four runs named in #1846 (43445675032,
43456120027, 43456485451, 43456676028). The scan flagged the failing shard of
each one as a signature hit with the expected test name, so a "no hit"
answer means something.

The result was 3 hits, all on 2026-11-13 between 15:47Z and 15:50Z. All of
them were runs named in #1846, and all came before #1842 merged. There were
**zero hits after 2026-11-13T17:27:44Z.**

## D3 — A different PDF failure came after the fix and is tracked elsewhere

17 failed integration-shard jobs fell after #1842. Four of them were
`internal/api/questionnaires` `TestExportPDF_SmokeTest` on shard B3
(2026-11-17 ×2, 2026-11-20 ×2). This is a **different signature.** The
browser connected, and the render ran out its 90s budget:

```
ATLAS_REQUIRE_PDF is set but export-pdf = 503, want 200 with a %PDF- body;
body="{\"error\":\"PDF export unavailable: render deadline exceeded, retr…"
```

It is not a recurrence of #1846, because the websocket dial is gone. It was
filed as #2743 and closed by #2746 (merged 2026-11-20T18:49:01Z: warm
Chrome before the integration shards, plus a test-isolation fix on B3). The
last occurrence was 2026-11-20T17:02Z, before that merge. Since then the
scanned jobs show no PDF test failure of either kind, which is a little over
7 days.

## D4 — The `flake-investigation` label needs no action

The issue notes that the repo has no `flake-investigation` label. It still
has none. `scripts/flake-counter.sh` runs `gh label create flake-investigation`
before it files an issue, so the first time the counter triggers, it creates
the label. Nothing breaks while the label is absent.
