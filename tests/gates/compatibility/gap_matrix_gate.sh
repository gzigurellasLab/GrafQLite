#!/usr/bin/env bash
set -euo pipefail

matrix="${1:-docs/compatibility/gap-matrix.md}"
test -f "$matrix"

awk '
  BEGIN {
    FS="|"
    required["SUPPORTED"]=1
    required["PARTIAL"]=1
    required["EXTENSION"]=1
    required["UNSUPPORTED"]=1
    required["OUT OF SCOPE"]=1
  }
  /^## Normative product contract$/ { in_contract=1; next }
  in_contract && /^\| Area \| Current evidence/ { exit }
  !in_contract || !/^\|/ || /^\| ---/ || $2 ~ /Capability/ { next }
  {
    capability=$2
    status=$3
    evidence=$4
    gsub(/^ +| +$/, "", capability)
    gsub(/^ +| +$/, "", status)
    gsub(/^ +| +$/, "", evidence)
    sub(/^`/, "", status); sub(/`$/, "", status)
    if (!(status == "SUPPORTED" || status == "PARTIAL" || status == "EXTENSION" || status == "UNSUPPORTED" || status == "OUT OF SCOPE")) {
      printf "invalid status for %s: %s\n", capability, status > "/dev/stderr"
      failed=1
    }
    seen[status]=1
    if (status == "SUPPORTED" || status == "PARTIAL") {
      if (evidence !~ /(Test[A-Za-z0-9_]+|go test|tests\/[A-Za-z0-9_./-]+\.(sh|py)|TCK|benchmark|fuzz|probe|gate)/) {
        printf "%s %s row has no executable test/gate evidence\n", status, capability > "/dev/stderr"
        failed=1
      }
    } else if (status == "EXTENSION") {
      if (evidence !~ /(Test[A-Za-z0-9_]+|tests\/[A-Za-z0-9_./-]+\.(sh|py)|probe|gate)/) {
        printf "EXTENSION %s row has no executable test/probe evidence\n", capability > "/dev/stderr"
        failed=1
      }
    } else if (status == "UNSUPPORTED") {
      if (evidence !~ /(Test[A-Za-z0-9_]+|tests\/[A-Za-z0-9_./-]+\.(sh|py)|unsupported|reject|gate)/) {
        printf "UNSUPPORTED %s row has no rejection evidence\n", capability > "/dev/stderr"
        failed=1
      }
    } else if (tolower(evidence) !~ /(scope|out of scope|not applicable|no product|not part)/) {
      printf "OUT OF SCOPE %s row has no explicit scope audit\n", capability > "/dev/stderr"
      failed=1
    }
    rows++
  }
  END {
    for (s in required) if (!seen[s]) {
      printf "missing normative status: %s\n", s > "/dev/stderr"
      failed=1
    }
    if (rows == 0) {
      print "normative contract table is empty" > "/dev/stderr"
      failed=1
    }
    exit failed
  }
' "$matrix"

# The detailed evidence table is normative too. It must use the same status
# vocabulary as the product-contract table; prose such as "verified" is not a
# release status because it can hide a partial or edition-gated surface.
awk '
  BEGIN { FS="|"; in_detail=0 }
  /^\| Area \| Current evidence/ { in_detail=1; next }
  in_detail && /^\| ---/ { next }
  in_detail && /^## / { exit }
  !in_detail || !/^\|/ { next }
  {
    area=$2
    evidence=$3
    status=$4
    gsub(/^ +| +$/, "", area)
    gsub(/^ +| +$/, "", status)
    gsub(/^ +| +$/, "", evidence)
    sub(/ +\(.*/, "", status)
    sub(/^`/, "", status); sub(/`$/, "", status)
    if (!(status == "SUPPORTED" || status == "PARTIAL" || status == "EXTENSION" || status == "UNSUPPORTED" || status == "OUT OF SCOPE")) {
      printf "invalid detailed status for %s: %s\n", area, status > "/dev/stderr"
      failed=1
    }
    if (status == "SUPPORTED" || status == "PARTIAL") {
      if (evidence !~ /(Test[A-Za-z0-9_]+|go test|internal\/[A-Za-z0-9_./-]+_test\.go|tests\/[A-Za-z0-9_./-]+\.(sh|py)|TCK|benchmark|fuzz|probe|gate|CI|differential corpus|fidelity tests)/) {
        printf "detailed %s row has no executable evidence: %s\n", status, area > "/dev/stderr"
        failed=1
      }
    } else if (status == "EXTENSION" && evidence !~ /(Test[A-Za-z0-9_]+|tests\/[A-Za-z0-9_./-]+\.(sh|py)|probe|gate)/) {
      printf "detailed EXTENSION row has no executable evidence: %s\n", area > "/dev/stderr"
      failed=1
    } else if (status == "UNSUPPORTED" && tolower(evidence) !~ /(unsupported|reject|test|gate)/) {
      printf "detailed UNSUPPORTED row has no rejection evidence: %s\n", area > "/dev/stderr"
      failed=1
    } else if (status == "OUT OF SCOPE" && tolower(evidence) !~ /(scope|out of scope|not applicable|no product|not part)/) {
      printf "detailed OUT OF SCOPE row has no scope audit: %s\n", area > "/dev/stderr"
      failed=1
    }
    rows++
  }
  END {
    if (rows == 0) {
      print "detailed evidence table is empty" > "/dev/stderr"
      failed=1
    }
    exit failed
  }
' "$matrix"

# Keep the normative evidence honest: every explicitly named Go test in the
# contract must still exist. Generic evidence such as TCK, differential, or a
# benchmark gate is intentionally left to the CI workflow checks above.
# Go test functions conventionally capitalize the first character after Test;
# requiring it avoids treating prose such as "Tests cover ..." as a symbol.
test_names=$(grep -Eo 'Test[A-Z][A-Za-z0-9_]+' "$matrix" | sort -u)
while IFS= read -r test_name; do
  test -n "$test_name" || continue
  if ! find . -name '*.go' -type f -print0 | xargs -0 grep -Eq "func ${test_name}\\("; then
    echo "matrix references missing test: ${test_name}" >&2
    exit 1
  fi
done <<< "$test_names"

# Script references are part of the evidence contract: a matrix row cannot
# claim a gate that is absent or merely local-only.
script_refs=$(grep -Eo 'tests/[A-Za-z0-9_./-]+\.(sh|py)' "$matrix" | sort -u)
while IFS= read -r script; do
  test -n "$script" || continue
  test -f "$script" || {
    echo "matrix references missing executable evidence: ${script}" >&2
    exit 1
  }
  grep -Fq "$script" .github/workflows/ci.yml || {
    echo "matrix evidence is not wired into CI: ${script}" >&2
    exit 1
  }
done <<< "$script_refs"

doc_refs=$(grep -Eo '(compatibility|operations)/[A-Za-z0-9_./-]+\.md' "$matrix" | sort -u)
while IFS= read -r doc; do
  test -n "$doc" || continue
  if [[ ! -f "$doc" && ! -f "docs/$doc" ]]; then
    echo "matrix references missing normative document: ${doc}" >&2
    exit 1
  fi
done <<< "$doc_refs"

echo "gap matrix contract: PASS"
