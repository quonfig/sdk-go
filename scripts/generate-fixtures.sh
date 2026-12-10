#!/usr/bin/env bash
# Regenerate internal/fixtures/*_generated_test.go from the sibling
# integration-test-data checkout, then move the generated sdk-go import to
# this module's major version. The generator at v2026.12.10 still emits
# "github.com/quonfig/sdk-go/v2"; remove the rewrite once it reads the module
# path from go.mod. CI runs this script and fails if the result differs from
# what is committed.
#
# Usage: scripts/generate-fixtures.sh   (from the sdk-go repo root)
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
itd="${ITD_DIR:-$root/../integration-test-data}"
module="$(awk '$1 == "module" { print $2; exit }' "$root/go.mod")"

(cd "$itd/generators" && npm ci --silent && npm run generate -- --target=go)

for f in "$root"/internal/fixtures/*_generated_test.go; do
  sed -i.bak "s#\"github.com/quonfig/sdk-go/v[0-9]*\"#\"${module}\"#" "$f"
  rm -f "$f.bak"
done
