#!/bin/sh
# Installs amatl, the generator of documents from Markdown, as a module of
# the shell in a directory of definitions. The module reads the collections
# of kind "amatl": each one a user may read is mounted in
# /usr/share/amatl/<key> before the first script that runs amatl.
#
#   misc/modules/amatl-module.sh /path/to/definitions VERSION
#   misc/modules/amatl-module.sh --file amatl.wasm /path/to/definitions
#
# The first form downloads amatl.wasm from the release of amatl and checks
# it against the SHA-256 the release publishes. The second takes a build of
# yours (make wasm in the repository of amatl). The module arrives disabled
# at the next synchronization.
set -eu

file=
if [ "${1:-}" = "--file" ]; then
	file=${2:?usage: $0 --file amatl.wasm DEFINITIONS_DIR}
	shift 2
fi

target=${1:?usage: $0 DEFINITIONS_DIR VERSION | --file amatl.wasm DEFINITIONS_DIR}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

if [ -z "$file" ]; then
	version=${2:?usage: $0 DEFINITIONS_DIR VERSION}
	base="https://github.com/Bornholm/amatl/releases/download/$version"

	curl -fsSL -o "$work/checksums.txt" "$base/checksums.txt"
	curl -fsSL -o "$work/amatl.wasm" "$base/amatl.wasm"

	grep -E '^[0-9a-f]{64}  amatl\.wasm$' "$work/checksums.txt" >"$work/expected.txt" || true

	if [ "$(wc -l <"$work/expected.txt")" -ne 1 ]; then
		echo "$0: checksums.txt does not list amatl.wasm once" >&2
		exit 1
	fi

	(cd "$work" && sha256sum -c --quiet expected.txt)
	file="$work/amatl.wasm"
fi

if [ "$(head -c 4 "$file" | od -An -tx1 | tr -d ' \n')" != "0061736d" ]; then
	echo "$0: $file is not a WebAssembly module" >&2
	exit 1
fi

module="$target/modules/amatl"
mkdir -p "$module"
cp -f "$file" "$module/amatl.wasm"

cat >"$module/module.yaml" <<'EOF'
description: "Documents depuis du Markdown : amatl render html doc.md > doc.html, puis render pdf --html - < doc.html > doc.pdf. Configurations : ls /usr/share/amatl"
file: amatl.wasm
collections:
  kind: amatl
  path: /usr/share/amatl
EOF

echo "amatl installed in $module. Synchronize the definitions, then enable the module."
echo "A configuration of amatl is a collection of kind amatl: $target/collections/<key>/ and $target/collections/<key>.yaml holding \"kind: amatl\"."
