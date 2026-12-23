#!/bin/bash
# check-dod-test-names.sh — fail if a Test name pinned in scripts/dod-slice*.sh
# matches no `func Test...` in any *_test.go (a renamed/deleted test would
# otherwise leave a DoD line vacuous).
#
# Usage: scripts/check-dod-test-names.sh [--help]
#   Example: scripts/check-dod-test-names.sh   # prints "ok" or the stale names
case "${1:-}" in -h|--help) sed -n '2,7p' "$0" | sed 's/^# \{0,1\}//'; exit 0;; esac
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
bad=0
for name in $(grep -ho "Test[A-Za-z0-9_]*" scripts/dod-slice*.sh | sort -u); do
  # prefix match: TestCrawlOnce covers TestCrawlOnceFoo
  if ! grep -rqE "^func ${name}" --include='*_test.go' cmd internal contracts; then
    echo "STALE: $name is pinned in scripts/dod-slice*.sh but no such test exists"; bad=1
  fi
done
[ "$bad" -eq 0 ] && echo "ok - every Test name pinned in dod-slice*.sh exists"
exit "$bad"
