#!/bin/sh
# Installs the modules of a hardness release in a directory of definitions:
# python3 with its standard library as a base, sqlite3 and jq. Each file is
# checked against the SHA-256 the release publishes.
#
#   misc/modules/hardness-modules.sh /path/to/definitions [version]
#
# The version defaults to the one go.mod pins, when the script runs from the
# repository. The modules arrive disabled at the next synchronization.
set -eu

target=${1:?usage: $0 DEFINITIONS_DIR [VERSION]}
version=${2:-}

if [ -z "$version" ]; then
	here=$(dirname "$0")
	version=$(sed -n 's/^[[:space:]]*github.com\/bornholm\/hardness \(v[^[:space:]]*\).*/\1/p' "$here/../../go.mod")
fi

if [ -z "$version" ]; then
	echo "$0: give the version of hardness" >&2
	exit 2
fi

base="https://github.com/Bornholm/hardness/releases/download/$version"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

files="python.wasm python-lib.tar.gz sqlite3.wasm jq.wasm modules-licenses.txt"

curl -fsSL -o "$work/modules-checksums.txt" "$base/modules-checksums.txt"

for file in $files; do
	curl -fsSL -o "$work/$file" "$base/$file"
done

# Every file must have its line: a file the list leaves out would go
# unchecked.
grep -E "^[0-9a-f]{64}  ($(echo "$files" | tr ' ' '|'))\$" "$work/modules-checksums.txt" >"$work/expected.txt" || true

if [ "$(wc -l <"$work/expected.txt")" -ne "$(echo "$files" | wc -w)" ]; then
	echo "$0: modules-checksums.txt does not list each file once" >&2
	exit 1
fi

(cd "$work" && sha256sum -c --quiet expected.txt)

# module DIR FILE DESCRIPTION [BASE_PATH BASE_FILE]
module() {
	dir="$target/modules/$1"
	mkdir -p "$dir"
	cp "$work/$2" "$dir/$2"
	cp "$work/modules-licenses.txt" "$dir/LICENSES.txt"

	{
		printf 'description: "%s"\n' "$3"
		printf 'file: %s\n' "$2"

		if [ $# -ge 5 ]; then
			cp "$work/$5" "$dir/$5"
			printf 'base:\n  path: %s\n  file: %s\n' "$4" "$5"
		fi
	} >"$dir/module.yaml"

	echo "$dir"
}

module python3 python.wasm "Python 3.15 et sa bibliothèque standard, sans réseau ni module sqlite3 : python3 script.py" /usr/local/lib python-lib.tar.gz
module sqlite3 sqlite3.wasm "Bases SQLite 3 tenues comme fichiers : sqlite3 base.db 'select 1'"
module jq jq.wasm "Filtre JSON : jq '.items[] | .name' data.json"
