#!/bin/bash
# run-all-tests.sh — the single entry point for the whole SwartzNet test
# environment. It builds both binaries, then runs:
#   1. the race-enabled unit suite (every package except the timing-sensitive
#      wirecompat/scenarios, mirroring the CI merge gate),
#   2. the per-slice binary Definition-of-Done scripts (drives the real CLI),
#   3. the web-client DoD (embed test + node --check + live smoke, incl. CSRF),
#   4. the whole-CLI end-to-end (every subcommand vs a live daemon),
#   5. the API robustness e2e (malformed / oversized / concurrent requests),
#   6. the Slice-13 CI-mirror gate (gofmt / vet / tidy + wire-compat goldens).
# Each stage is tallied; a non-zero exit means at least one stage failed, and
# the output names every failing script.
#
# Parallelism (only where proven safe; see the port table in the script):
#   - the unit stage runs in the background while DoD slices 0-6 run (they are
#     bash+curl against the built binary, each with its own mktemp dir and
#     disjoint ports) at most -j N at a time;
#   - slices 7-10 and 12 run `go test -race` plus a daemon on disjoint ports, so
#     they run at most -j N at a time after the unit stage; slice 11 rebuilds
#     dist/, which the others execute, so it runs alone after them; slice 13
#     runs alone at the end because `go mod tidy` rewrites go.mod/go.sum.
# Ports in use by the scripts: slice2 20170/20171, slice3 20172, slice4 17654,
# slice5 25601-25605, slice6 26610/26611, slice7-10 267xx-270xx, webclient 7698,
# e2e-cli 7697, smoke-web 7699, e2e-api-robustness 7692.
#
# Usage:
#   scripts/run-all-tests.sh              # everything (parallel where safe)
#   scripts/run-all-tests.sh --quick      # skip the slow per-slice DoD sweep
#   scripts/run-all-tests.sh --serial     # run every stage one after another
#   scripts/run-all-tests.sh -j 2         # at most 2 parallel DoD slices (default 4)
#   scripts/run-all-tests.sh --help       # this text
# Logs go to a fresh mktemp dir (printed at the end; removed when all pass).
set -u
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
. "$(dirname "${BASH_SOURCE[0]}")/go-env.sh"
QUICK=0; SERIAL=0; JOBS=4
while [ $# -gt 0 ]; do
  case "$1" in
    --quick) QUICK=1;;
    --serial) SERIAL=1;;
    -j) shift; JOBS="${1:-}"; case "$JOBS" in ''|*[!0-9]*|0) echo "-j needs a positive integer" >&2; exit 2;; esac;;
    -h|--help) sed -n '2,/^# Logs go/p' "$0" | sed 's/^# \{0,1\}//'; exit 0;;
    *) echo "unknown argument: $1 (see --help)" >&2; exit 2;;
  esac
  shift
done
cd "$ROOT"
LOGDIR=$(mktemp -d "${TMPDIR:-/tmp}/swartznet-rat.XXXXXX")
STAGES=0; FAILED=0
declare -a RESULTS
record() { # <name> <rc>
  STAGES=$((STAGES+1))
  if [ "$2" -eq 0 ]; then RESULTS+=("PASS  $1"); else RESULTS+=("FAIL  $1"); FAILED=$((FAILED+1)); fi
}
stage() {
  local name="$1"; shift
  printf '\n\033[1m── %s ──\033[0m\n' "$name"
  local t0=$SECONDS
  "$@"; local rc=$?
  record "$name ($((SECONDS-t0))s)" "$rc"
}

# 0. build both binaries (the CLI embeds the web assets).
build() {
  CGO_ENABLED=0 "$GO" build -o dist/swartznet ./cmd/swartznet || return 1
  ./scripts/build-gui.sh dev >/dev/null 2>&1 || return 1
  echo "both binaries built"
}
stage "build binaries" build

# 1. race unit suite (exclude the timing-sensitive scenarios, like CI).
unit() {
  local pkgs
  pkgs=$("$GO" list ./... | grep -Ev '/internal/wirecompat/scenarios(/|$)')
  "$GO" test -race -count=1 $pkgs
}

# 2. per-slice binary DoD sweep.
run_slice() { # <script>: one slice, log under $LOGDIR, one verdict line
  local b; b=$(basename "$1")
  if bash "$1" >"$LOGDIR/$b.log" 2>&1; then echo "  ok    $b"; else echo "  FAIL  $b (log: $LOGDIR/$b.log)"; tail -3 "$LOGDIR/$b.log" | sed 's/^/        /'; fi
}
export -f run_slice; export LOGDIR
sweep_parallel() { # slices that are bash+curl only: bounded parallelism
  local out; out=$(printf '%s\n' "$@" | xargs -P "$JOBS" -I{} bash -c 'run_slice {}')
  printf '%s\n' "$out"
  ! printf '%s\n' "$out" | grep -q '^  FAIL'
}
sweep_serial() {
  local rc=0 s out
  for s in "$@"; do out=$(run_slice "$s"); printf '%s\n' "$out"; case "$out" in *"  FAIL"*) rc=1;; esac; done
  return $rc
}
PAR_SLICES=(); LATE_SLICES=(); SER_SLICES=()
for s in $(ls scripts/dod-slice*.sh | sort -V); do
  n=${s##*dod-slice}; n=${n%.sh}
  if [ "$n" -le 6 ]; then PAR_SLICES+=("$s"); elif [ "$n" -eq 11 ]; then SER_SLICES+=("$s"); elif [ "$n" -le 12 ]; then LATE_SLICES+=("$s"); fi
done   # slice 13 is its own stage below

if [ "$SERIAL" -eq 1 ]; then
  stage "unit tests (-race, CI set)" unit
  if [ "$QUICK" -eq 0 ]; then
    stage "per-slice DoD 0-6" sweep_serial "${PAR_SLICES[@]}"
    stage "per-slice DoD 7-12" sweep_serial "${LATE_SLICES[@]}" "${SER_SLICES[@]}"
  fi
else
  printf '\n\033[1m── unit tests (-race, CI set) [background] ──\033[0m\n'
  UNIT_T0=$SECONDS
  ( unit >"$LOGDIR/unit.log" 2>&1; echo $? >"$LOGDIR/unit.rc" ) &
  UNIT_PID=$!
  if [ "$QUICK" -eq 0 ]; then
    stage "per-slice DoD 0-6 (parallel, -j $JOBS)" sweep_parallel "${PAR_SLICES[@]}"
  fi
  wait "$UNIT_PID"
  urc=$(cat "$LOGDIR/unit.rc")
  grep -Ev '^ok |no test files' "$LOGDIR/unit.log" | tail -40
  record "unit tests (-race, CI set) ($((SECONDS-UNIT_T0))s, overlapped)" "$urc"
  if [ "$QUICK" -eq 0 ]; then
    stage "per-slice DoD 7-10, 12 (parallel, -j $JOBS)" sweep_parallel "${LATE_SLICES[@]}"
    stage "per-slice DoD 11 (alone)" sweep_serial "${SER_SLICES[@]}"
  fi
fi
[ "$QUICK" -eq 1 ] && echo "(--quick: skipping the per-slice DoD sweep)"

# 3-5. web-client DoD, whole-CLI e2e, API robustness (serial: fixed ports).
stage "web-client DoD" bash scripts/dod-webclient.sh
stage "CLI end-to-end" bash scripts/e2e-cli.sh
stage "API robustness e2e" bash scripts/e2e-api-robustness.sh

# 6. CI-mirror gate (gofmt/vet/tidy + goldens); alone: it rewrites go.mod/go.sum.
stage "CI-mirror gate (dod-slice13)" bash scripts/dod-slice13.sh

# ---- summary ----
printf '\n\033[1m═══ summary ═══\033[0m\n'
for r in "${RESULTS[@]}"; do
  case "$r" in FAIL*) printf '\033[31m%s\033[0m\n' "$r";; *) printf '\033[32m%s\033[0m\n' "$r";; esac
done
printf '\n%d stage(s), %d failed\n' "$STAGES" "$FAILED"
if [ "$FAILED" -eq 0 ]; then rm -rf "$LOGDIR"; else echo "logs kept in $LOGDIR"; fi
[ "$FAILED" -eq 0 ]
