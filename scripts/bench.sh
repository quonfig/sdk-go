#!/usr/bin/env bash
# Run the canonical SDK benchmark workload from integration-test-data bench/
# (qfg-hcu43.1) and print one JSON line per scenario x case x telemetry x
# context_mode, as bench/README.md specifies. Not a CI gate: wall-clock time
# on shared machines is too noisy. Allocations are exact.
#
# Usage: scripts/bench.sh [out-file]          (default: stdout)
#   QUONFIG_ITD_DIR=<path>     integration-test-data checkout to read
#                              (default: ../integration-test-data)
#   QUONFIG_BENCH_ONLY=<id>    run one scenario (flag-static, flag-targeted,
#                              log-level, miss). miss alone fails the
#                              telemetry sink check: a read of an unknown key
#                              with no context gives sdk-go nothing to send.
# A full run takes about 5 minutes: 40 lines, each a warmup plus 5 measured
# runs of at least 1 s, plus up to 75 s while the runner waits for the
# telemetry sinks to receive a POST (default sync interval 60 s).
set -euo pipefail

cd "$(dirname "$0")/.."

out="${1:-}"
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT

# sdk_version: the released version, or <version>+<short sha> when HEAD is
# not the tagged commit (or the tree is dirty).
tag="$(git describe --tags --abbrev=0 --match 'v*' 2>/dev/null || echo v0.0.0)"
version="${tag#v}"
if [ "$(git rev-parse HEAD)" != "$(git rev-parse "$tag^{commit}" 2>/dev/null || true)" ] \
  || ! git diff --quiet HEAD -- 2>/dev/null; then
  version="${version}+$(git rev-parse --short HEAD)"
fi

case "$(uname -s)" in
  Darwin) cpu="$(sysctl -n machdep.cpu.brand_string) $(uname -m)" ;;
  *) cpu="$(grep -m1 'model name' /proc/cpuinfo 2>/dev/null | cut -d: -f2- | sed 's/^ *//') $(uname -m)" ;;
esac

QUONFIG_BENCH=1 \
QUONFIG_BENCH_OUT="$tmp" \
QUONFIG_BENCH_SDK_VERSION="$version" \
QUONFIG_BENCH_CPU="$cpu" \
  go test -run '^TestITDBenchRunner$' -count=1 -timeout 30m -v . >&2

if [ -n "$out" ]; then
  cp "$tmp" "$out"
else
  cat "$tmp"
fi
