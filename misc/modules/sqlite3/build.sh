#!/bin/sh
# Builds the sqlite3 shell as a WASI preview 1 module, to add to the shell of
# lightness as the command "sqlite3".
#
#   WASI_SDK=/path/to/wasi-sdk SQLITE=/path/to/sqlite-amalgamation ./build.sh [out.wasm]
#
# WASI_SDK is an unpacked release of https://github.com/WebAssembly/wasi-sdk
# and SQLITE an unpacked amalgamation from https://sqlite.org/download.html,
# the directory that holds shell.c and sqlite3.c. Tested with wasi-sdk 35 and
# SQLite 3.55.
set -eu

: "${WASI_SDK:?set WASI_SDK to an unpacked wasi-sdk}"
: "${SQLITE:?set SQLITE to an unpacked SQLite amalgamation}"

here=$(cd "$(dirname "$0")" && pwd)
out=${1:-sqlite3.wasm}

# WASI has neither popen nor a write-ahead log shared between processes, and
# the shell of lightness has no other program for .system to start.
"$WASI_SDK/bin/clang" --target=wasm32-wasip1 --sysroot="$WASI_SDK/share/wasi-sysroot" -O2 \
  -include "$here/nopopen.h" -o "$out" "$SQLITE/shell.c" "$SQLITE/sqlite3.c" \
  -DSQLITE_THREADSAFE=0 -DSQLITE_OMIT_LOAD_EXTENSION -DSQLITE_OMIT_WAL \
  -DSQLITE_NOHAVE_SYSTEM \
  -D_WASI_EMULATED_SIGNAL -D_WASI_EMULATED_PROCESS_CLOCKS -D_WASI_EMULATED_GETPID \
  -lwasi-emulated-signal -lwasi-emulated-process-clocks -lwasi-emulated-getpid

echo "$out"
