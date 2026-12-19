#!/usr/bin/env bash
# Cyclomatic complexity gate for every non-test Go file.
#
# New functions may not go over 15. The functions listed in
# scripts/gocyclo-baseline.txt were already over 15 when this check came in;
# each may stay at its listed score or drop, but never rise. When one drops,
# lower its line in the baseline (or remove it once it is at 15 or less).
set -euo pipefail
cd "$(dirname "$0")/.."
limit=15
baseline=scripts/gocyclo-baseline.txt
fail=0
while read -r score name; do
  allowed=$(awk -v n="$name" '$2 == n { print $1 }' "$baseline")
  if [[ -z "$allowed" ]]; then
    echo "::error::$name has complexity $score (limit $limit)"
    fail=1
  elif (( score > allowed )); then
    echo "::error::$name rose from $allowed to $score"
    fail=1
  fi
done < <(gocyclo -over "$limit" -ignore '_test' . | awk '{ sub(/:.*/, "", $4); print $1, $3 "@" $4 }')
exit "$fail"
