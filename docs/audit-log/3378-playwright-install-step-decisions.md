# #3378: Playwright chromium install step, follow-up

- detection_tier_actual: manual_review (the review of #3345)
- detection_tier_target: unit (the script's self-test)

## Calls

| Call                                                                             | Why                                                                                                                                                                           |
| -------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Script total 776s: download 90s, apt 120s, repair 20s, launch 30s, kill grace 5s | Leaves just over 3 of the step's 16 minutes for the cache restore. `SEGMENT_DOWNLOAD_TIMEOUT_MINS` limits each 128 MB segment, not the whole restore, so that is not a bound. |
| `pkill` of `apt-get` and `dpkg` by name after a failed apt attempt               | apt starts dpkg with `setsid`, so `timeout`'s group signal misses it. The runner is thrown away after the job, so killing by name has nothing else to hit that matters.       |
| Kill after any failed attempt, not only a timed-out one                          | A lock holder that made apt fail would also fail the next attempt.                                                                                                            |
| A browser that does not launch fails the step and is not reinstalled             | The finding asks for it to be noticed. The error names the cache entry to delete.                                                                                             |
