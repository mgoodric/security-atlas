#!/usr/bin/env bash
#
# nightly-report.sh — #3380
#
# Open, or comment on, the one issue that says the nightly full CI run on
# `main` is not green. The report names the failed jobs and the commits since
# the last green nightly. nightly-report.yml runs it.
#
# The issue stays open until someone closes it; the next red night after that
# opens a new one. Commit subjects are wrapped in backticks so that an `@name`
# in one notifies nobody.
#
# A red scan job (SCAN_JOBS) shows only as "a scheduled check failed".
#
# It reports a red `Main check` the same way.
#
# Env: REPO, RUN_ID, RUN_URL, HEAD_SHA, CONCLUSION, GH_TOKEN. TITLE, WORKFLOW
# and EVENT default to the nightly's.
# Needs: gh, jq. Self-test: bash scripts/nightly-report_test.sh

set -euo pipefail

: "${REPO:?}" "${RUN_ID:?}" "${RUN_URL:?}" "${HEAD_SHA:?}" "${CONCLUSION:?}"

TITLE="${TITLE:-Nightly full CI is red on main}"
WORKFLOW="${WORKFLOW:-ci.yml}"
EVENT="${EVENT:-schedule}"
MAX_COMMITS=100
SCAN_JOBS='govulncheck|npm audit|Trivy'

if [[ "$CONCLUSION" == "success" ]]; then
  echo "nightly-report: run $RUN_ID is green; nothing to file"
  exit 0
fi

# The API lists newest first. The failing run is not a success, so the first
# successful scheduled run is the last green night.
last_green="$(gh api "repos/$REPO/actions/workflows/$WORKFLOW/runs?event=$EVENT&branch=main&status=success&per_page=1" \
  --jq '.workflow_runs[0].head_sha // empty')"

failed="$(gh api --paginate "repos/$REPO/actions/runs/$RUN_ID/jobs?per_page=100" \
  --jq '.jobs[] | select(.conclusion != "success" and .conclusion != "skipped") | "- \(.name): \(.conclusion)"')"

# The issue is public. A red dependency or image scan is not named as one.
if grep -E "$SCAN_JOBS" <<<"$failed" >/dev/null; then
  failed="$(grep -vE "$SCAN_JOBS" <<<"$failed" || true)"
  failed="${failed:+$failed$'\n'}- a scheduled check failed: $RUN_URL"
fi

# shellcheck disable=SC2016 # jq program; the backticks are literal
format='"- \(.sha[0:9]) `\(.commit.message | split("\n")[0] | gsub("`"; ""))`"'
if [[ -n "$last_green" ]]; then
  # Without per_page, compare returns the newest 250, oldest first. With it,
  # it returns the oldest 250.
  compare="$(gh api "repos/$REPO/compare/$last_green...$HEAD_SHA")"
  total="$(jq -r '.total_commits' <<<"$compare")"
  commits="$(jq -r ".commits | reverse | .[:$MAX_COMMITS][] | $format" <<<"$compare")"
  heading="Commits since the last green run (\`${last_green:0:9}\`): $total"
  if ((total > MAX_COMMITS)); then
    heading="$heading, newest $MAX_COMMITS shown"
  fi
  if ((total == 0)); then
    commits="None: the same commit was green before. Suspect a flake or an outside change."
  fi
else
  commits="$(gh api "repos/$REPO/commits?sha=$HEAD_SHA&per_page=20" --jq ".[] | $format")"
  heading="No earlier green run on record. The 20 newest commits"
fi

body="$(
  cat <<REPORT
Run: $RUN_URL
Conclusion: $CONCLUSION at \`${HEAD_SHA:0:9}\`

### Jobs not green

${failed:-"- none listed"}

### $heading

$commits
REPORT
)"

existing="$(gh issue list --repo "$REPO" --state open --author "app/github-actions" \
  --search "in:title \"$TITLE\"" --json number,title \
  --jq "[.[] | select(.title == \"$TITLE\")][0].number // empty")"

if [[ -n "$existing" ]]; then
  gh issue comment "$existing" --repo "$REPO" --body "$body"
else
  gh issue create --repo "$REPO" --title "$TITLE" --body "$body"
fi
