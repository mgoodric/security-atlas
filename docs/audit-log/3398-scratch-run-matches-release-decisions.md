# 3398: the scratch run matches the release's push, tagging and attestation

detection_tier_actual: none
detection_tier_target: none

## Decisions

| Decision                                                  | Why                                                                                                                                   |
| --------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------- |
| The scratch steps use the release's lines; no script      | A script needs a checkout and `contents: read` in both jobs, and changes the release job.                                             |
| The tests compare whole shell lines, not flag names       | Only the image name, the source list and the line that fills `tags` may differ.                                                       |
| The attestation is a job of its own                       | It needs `attestations: write`, which neither other job should hold. No `artifact-metadata`: that is for images pushed to a registry. |
| A throwaway file is attested, not the image               | `release.yml`'s attestation of archives has no sign of having passed; the image one runs on every edge build.                         |
| The success line of the tag step moved to a step after it | The tag step can then equal the release's to the last line.                                                                           |

## What it does not cover

- The release attests a glob of several files and picks up to four to verify; the
  scratch run attests and verifies one.
- Keyless signing and the attestation run only when the maintainer starts the
  workflow.
