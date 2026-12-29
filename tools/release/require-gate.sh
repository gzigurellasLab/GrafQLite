#!/usr/bin/env bash
# Fail unless COMMIT is on master and passed the CI release gate.
set -euo pipefail

if [ "$#" -ne 2 ]; then
    echo "usage: ./tools/release/require-gate.sh OWNER/REPOSITORY COMMIT" >&2
    exit 2
fi
repository="$1"
commit="$(git rev-parse --verify "$2^{commit}")"

if ! git merge-base --is-ancestor "$commit" origin/master; then
    echo "error: $commit is not on master; releases are tagged there" >&2
    exit 1
fi

# "latest" keeps only the newest run of the check, so a rerun replaces a failure.
# A commit can still have one result per workflow run: all of them must pass.
results="$(gh api --method GET "repos/$repository/commits/$commit/check-runs" \
    -f check_name='Release gate aggregate' -f filter=latest -F per_page=100 \
    --jq '.check_runs[] | select(.app.slug == "github-actions") | .conclusion // .status')"
if [ -z "$results" ]; then
    echo "error: the release gate has not run for $commit" >&2
    exit 1
fi
if grep -qvx success <<<"$results"; then
    echo "error: the release gate did not pass for $commit: $(tr '\n' ' ' <<<"$results")" >&2
    echo "Rerun this job after CI is green for that commit." >&2
    exit 1
fi
echo "release gate passed for $commit"
