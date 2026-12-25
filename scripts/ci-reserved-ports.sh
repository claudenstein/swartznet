#!/usr/bin/env bash
#
# Windows CI only: check that the node starts when Windows hands out a TCP port
# whose number is reserved for UDP. Hyper-V, WSL and Docker cause this on real PCs.
#
# It moves the system's automatic TCP range to a free block of 255 ports, reserves
# those numbers for UDP, runs TestReservedPortBlock, and restores both settings. It needs an
# administrator shell and refuses to run outside GitHub Actions.
#
# Usage: scripts/ci-reserved-ports.sh
set -euo pipefail

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
    sed -n '3,10p' "$0" | sed 's/^# \{0,1\}//'
    exit 0
fi
if [[ "${GITHUB_ACTIONS:-}" != "true" || "${RUNNER_OS:-}" != "Windows" ]]; then
    echo "$0: changes system network settings; runs only on a Windows GitHub Actions runner" >&2
    exit 2
fi

# Built first: the compiler and module downloads should not run on the odd range.
go test -c -o reserved-ports.test.exe ./internal/engine

block=""
restore() {
    [[ -z "$block" ]] || netsh int ipv4 delete excludedportrange protocol=udp startport="$block" numberofports=255 || true
    netsh int ipv4 set dynamicport tcp start=49152 num=16384 || true
    rm -f reserved-ports.test.exe
}
trap restore EXIT
# Windows refuses a block with a port in use or already reserved. Stay above 32767:
# the node's own retries use the ports below.
for start in 40000 41000 42000 43000 44000 45000; do
    if netsh int ipv4 add excludedportrange protocol=udp startport="$start" numberofports=255; then
        block=$start
        break
    fi
done
[[ -n "$block" ]] || { echo "$0: no free block of ports to reserve" >&2; exit 1; }
netsh int ipv4 set dynamicport tcp start="$block" num=255
netsh int ipv4 show excludedportrange protocol=udp

SWARTZNET_RESERVED_PORTS=1 ./reserved-ports.test.exe -test.run '^TestReservedPortBlock$' -test.v | tee reserved-ports.log
# A skipped or renamed test must not look like a pass.
grep -q -- '--- PASS: TestReservedPortBlock' reserved-ports.log
