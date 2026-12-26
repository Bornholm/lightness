#!/usr/bin/env bash
# Builds one zip per Web extension, ready for /admin/extensions:
#   dist/extensions/<id>.zip       the reference extensions and the examples
#   dist/test-extensions/<id>.zip  extensions that only the browser tests use
# Each package gets the built SDK as lightness-sdk.js. The reference
# extensions also get the shared base.css, its font and dom.js. The pdf and design extensions get
# pdf.js from web/node_modules/pdfjs-dist (a devDependency of web/, so
# install the dependencies of web/ first), and the design extension gets
# js-yaml the same way: the link extensions/design/js-yaml.mjs is for the
# tests, find leaves it out. Nothing is fetched.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
sdk="$root/sdk/extension/dist/index.js"
[[ -f "$sdk" ]] || { echo "build.sh: build the SDK first ($sdk is missing)" >&2; exit 1; }

out="$root/dist/extensions"
test_out="$root/dist/test-extensions"
rm -rf "$out" "$test_out"
mkdir -p "$out" "$test_out"

pdfjs="$root/web/node_modules/pdfjs-dist"
jsyaml="$root/web/node_modules/js-yaml"

stage="$(mktemp -d "$root/dist/.extensions-XXXXXX")"
trap 'rm -rf "$stage"' EXIT

# pdf.js for the pdf extension: the minified build, the worker module (loaded
# on the main thread, the frame cannot start a Worker), the JavaScript
# decoders the worker imports for JPEG 2000 and JBIG2 images when WebAssembly
# is off, and the licenses. No source map, no wasm, no cmap, no font.
add_pdfjs() {
  local work="$1"
  [[ -f "$pdfjs/build/pdf.min.mjs" ]] || { echo "build.sh: install the dependencies of web/ first ($pdfjs is missing)" >&2; exit 1; }
  mkdir -p "$work/pdfjs/wasm"
  cp "$pdfjs/build/pdf.min.mjs" "$pdfjs/build/pdf.worker.min.mjs" "$pdfjs/LICENSE" "$work/pdfjs/"
  cp "$pdfjs/wasm/openjpeg_nowasm_fallback.js" "$pdfjs/wasm/jbig2_nowasm_fallback.js" \
    "$pdfjs/wasm/LICENSE_OPENJPEG" "$pdfjs/wasm/LICENSE_PDFJS_OPENJPEG" \
    "$pdfjs/wasm/LICENSE_JBIG2" "$pdfjs/wasm/LICENSE_PDFJS_JBIG2" "$work/pdfjs/wasm/"
  # A version file says what was bundled.
  sed -n 's/^ *"version": *"\([^"]*\)".*/pdfjs-dist \1/p' "$pdfjs/package.json" | head -n1 > "$work/pdfjs/VERSION.txt"
}

# js-yaml for the design extension: the browser build and its license.
add_jsyaml() {
  local work="$1"
  [[ -f "$jsyaml/dist/browser/js-yaml.esm.min.mjs" ]] || { echo "build.sh: install the dependencies of web/ first ($jsyaml is missing)" >&2; exit 1; }
  cp "$jsyaml/dist/browser/js-yaml.esm.min.mjs" "$work/js-yaml.mjs"
  cp "$jsyaml/LICENSE" "$work/js-yaml.LICENSE.txt"
  sed -n 's/^ *"version": *"\([^"]*\)".*/js-yaml \1/p' "$jsyaml/package.json" | head -n1 > "$work/js-yaml.VERSION.txt"
}

package() {
  local dir="$1" dest="$2" shared="$3"
  local id
  id="$(sed -n 's/^ *"id": *"\([a-z0-9]*\)".*/\1/p' "$dir/manifest.json" | head -n1)"
  [[ -n "$id" ]] || { echo "build.sh: no id in $dir/manifest.json" >&2; exit 1; }
  local work="$stage/$id"
  mkdir -p "$work"
  (cd "$dir" && find . -type f ! -name 'README.md' -print0 | xargs -0 -I{} cp --parents {} "$work/")
  cp "$sdk" "$work/lightness-sdk.js"
  if [[ "$id" == pdf ]]; then add_pdfjs "$work"; fi
  if [[ "$id" == design ]]; then add_jsyaml "$work"; add_pdfjs "$work"; fi
  if [[ "$shared" == yes ]]; then
    cp "$root/extensions/shared/base.css" "$root/extensions/shared/dom.js" "$work/"
    cp "$root"/internal/http/assets/fonts/inter-latin-????????.woff2 "$work/inter.woff2"
    cp "$root/internal/http/assets/fonts/inter.LICENSE.txt" "$work/"
  fi
  rm -f "$dest/$id.zip"
  # Fixed dates and no extra attributes: the same sources give the same zip.
  find "$work" -exec touch -h -d '2000-01-01T00:00:00Z' {} +
  (cd "$work" && find . -type f | LC_ALL=C sort | sed 's#^\./##' | zip -qX -D "$dest/$id.zip" -@)
  echo "  $dest/$id.zip"
}

for dir in "$root"/extensions/qcm "$root"/extensions/form "$root"/extensions/diagram \
  "$root"/extensions/pdf "$root"/extensions/html "$root"/extensions/memory "$root"/extensions/design; do
  package "$dir" "$out" yes
done
for dir in "$root"/extensions/examples/*/; do
  [[ -f "$dir/manifest.json" ]] && package "${dir%/}" "$out" no
done
for dir in "$root"/web/e2e/fixtures/extensions/*/; do
  [[ -f "$dir/manifest.json" ]] && package "${dir%/}" "$test_out" no
done
