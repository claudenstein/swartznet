# dod-lib.sh — shared helpers for the dod-slice*.sh scripts (source it; do not run).
# Expects the caller to define: GO, WORK, ok(), fail(). Run from the repo root.

# run_go <log-name> <pkg> <-run regexp> <description>
# `go test -run` exits 0 with "[no tests to run]" when a pinned name has been
# renamed or deleted, which used to turn that DoD line into a silent pass. So
# run with -v and require evidence for EVERY alternative of the pattern: a name
# starting with "Test" must have a "--- PASS: <name>..." line (prefix match, so
# TestCrawlOnce covers TestCrawlOnceFoo); any other fragment (e.g. "Golden")
# must appear in at least one passing test's name.
run_go() {
  local log="$WORK/$1.log" alt missing=""
  if ! $GO test -race -v "$2" -run "$3" -count=1 >"$log" 2>&1; then
    fail "$4 — $(tail -4 "$log")"; return
  fi
  local IFS='|'
  for alt in $3; do
    case "$alt" in
      Test*) grep -Eq "^[[:space:]]*--- PASS: ${alt}" "$log" || missing="$missing $alt" ;;
      *)     grep -Eq "^[[:space:]]*--- PASS: .*${alt}" "$log" || missing="$missing $alt" ;;
    esac
  done
  if [ -n "$missing" ]; then
    fail "$4 — pinned test(s) matched nothing (renamed or deleted?):$missing"
  else
    ok "$4"
  fi
}
