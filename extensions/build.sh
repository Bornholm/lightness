#!/usr/bin/env bash
# Builds one zip per Web extension, ready for /admin/extensions:
#   dist/extensions/<id>.zip       the reference extensions and the examples
#   dist/test-extensions/<id>.zip  extensions that only the browser tests use
# Each package gets the built SDK as lightness-sdk.js. The reference
# extensions also get the shared base.css and dom.js. Nothing is fetched.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
sdk="$root/sdk/extension/dist/index.js"
[[ -f "$sdk" ]] || { echo "build.sh: build the SDK first ($sdk is missing)" >&2; exit 1; }

out="$root/dist/extensions"
test_out="$root/dist/test-extensions"
rm -rf "$out" "$test_out"
mkdir -p "$out" "$test_out"

stage="$(mktemp -d "$root/dist/.extensions-XXXXXX")"
trap 'rm -rf "$stage"' EXIT

package() {
  local dir="$1" dest="$2" shared="$3"
  local id
  id="$(sed -n 's/^ *"id": *"\([a-z0-9]*\)".*/\1/p' "$dir/manifest.json" | head -n1)"
  [[ -n "$id" ]] || { echo "build.sh: no id in $dir/manifest.json" >&2; exit 1; }
  local work="$stage/$id"
  mkdir -p "$work"
  (cd "$dir" && find . -type f ! -name 'README.md' -print0 | xargs -0 -I{} cp --parents {} "$work/")
  cp "$sdk" "$work/lightness-sdk.js"
  if [[ "$shared" == yes ]]; then
    cp "$root/extensions/shared/base.css" "$root/extensions/shared/dom.js" "$work/"
  fi
  rm -f "$dest/$id.zip"
  # Fixed dates and no extra attributes: the same sources give the same zip.
  find "$work" -exec touch -h -d '2000-01-01T00:00:00Z' {} +
  (cd "$work" && find . -type f | LC_ALL=C sort | sed 's#^\./##' | zip -qX -D "$dest/$id.zip" -@)
  echo "  $dest/$id.zip"
}

for dir in "$root"/extensions/qcm "$root"/extensions/form "$root"/extensions/diagram; do
  package "$dir" "$out" yes
done
for dir in "$root"/extensions/examples/*/; do
  [[ -f "$dir/manifest.json" ]] && package "${dir%/}" "$out" no
done
for dir in "$root"/web/e2e/fixtures/extensions/*/; do
  [[ -f "$dir/manifest.json" ]] && package "${dir%/}" "$test_out" no
done
