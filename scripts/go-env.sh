# go-env.sh — picks the Go toolchain for the scripts here (source it; do not run).
# Order: $GO if set, then /usr/local/go (this project's usual install; a system
# `go` may be older), then `go` from PATH (GitHub runners). Its directory goes
# first in PATH so gofmt and child scripts use the same toolchain.
if [ -z "${GO:-}" ]; then
  if [ -x /usr/local/go/bin/go ]; then GO=/usr/local/go/bin/go; else GO="$(command -v go || true)"; fi
fi
if ! GO="$(command -v "${GO:-go}")"; then echo "Go toolchain not found: install it or set GO=/path/to/go" >&2; exit 1; fi
export GO PATH="$(dirname "$GO"):$PATH"
