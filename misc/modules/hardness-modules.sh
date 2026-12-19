#!/bin/sh
# Installs the modules of a hardness release in a directory of definitions:
# python3 with numpy, pandas and its standard library as a base, sqlite3 and
# jq. Each file is checked against the SHA-256 the release publishes.
#
#   misc/modules/hardness-modules.sh [--no-data] /path/to/definitions [version]
#
# --no-data leaves numpy and pandas out: the base of python3 is then its
# standard library alone, 2.9 MB to download instead of 22 MB, and the
# shell of a session that may run Python holds 13 MB of it instead of 87 MB.
#
# The version defaults to the one go.mod pins, when the script runs from the
# repository. The modules arrive disabled at the next synchronization.
set -eu

data=yes
if [ "${1:-}" = "--no-data" ]; then
	data=no
	shift
fi

target=${1:?usage: $0 [--no-data] DEFINITIONS_DIR [VERSION]}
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

if [ "$data" = yes ]; then
	files="python.wasm python-lib-compiled.tar.gz python-data.tar.gz sqlite3.wasm jq.wasm modules-licenses.txt"
else
	files="python.wasm python-lib.tar.gz sqlite3.wasm jq.wasm modules-licenses.txt"
fi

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

# A module has one base: numpy and pandas join the standard library in a
# single archive, unpacked in the order the release gives, the library first.
if [ "$data" = yes ]; then
	mkdir "$work/base"
	tar -xzf "$work/python-lib-compiled.tar.gz" -C "$work/base"
	tar -xzf "$work/python-data.tar.gz" -C "$work/base"
	# GNU tar packs the same bytes on any machine, so the base keeps its
	# digest and the pages their cache; another tar packs what it can.
	if tar --version 2>/dev/null | grep -q GNU; then
		tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -cf - -C "$work/base" . | gzip -n >"$work/python-base.tar.gz"
	else
		tar -cf - -C "$work/base" . | gzip -n >"$work/python-base.tar.gz"
	fi
	pybase=python-base.tar.gz
	pydescription="Python 3.15 avec numpy, pandas et sa bibliothèque standard, sans réseau : python3 script.py"
else
	pybase=python-lib.tar.gz
	pydescription="Python 3.15 et sa bibliothèque standard, sans réseau : python3 script.py"
fi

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

module python3 python.wasm "$pydescription" /usr/local/lib "$pybase"
module sqlite3 sqlite3.wasm "Bases SQLite 3 tenues comme fichiers : sqlite3 base.db 'select 1'"
module jq jq.wasm "Filtre JSON : jq '.items[] | .name' data.json"
