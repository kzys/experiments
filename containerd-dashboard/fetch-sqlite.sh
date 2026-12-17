#!/bin/sh
# Downloads the official WebAssembly build of SQLite to the directory $1.
set -eu

version=3.55.0-build1
sha512=d9a8c735bc94cb6b984114912731ce57f0287de57609fd04b9783fde80af96f25aed05eeaf1d81127e58883b02a6751c8a55dbb5cd7bf137f9ba6d59a5867904

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -sSfL -o "$tmp/sqlite.tgz" \
  "https://registry.npmjs.org/@sqlite.org/sqlite-wasm/-/sqlite-wasm-$version.tgz"
echo "$sha512  $tmp/sqlite.tgz" | sha512sum -c - >/dev/null
tar -xzf "$tmp/sqlite.tgz" -C "$tmp"
mkdir -p "$1"
cp "$tmp"/package/dist/index.mjs "$tmp"/package/dist/sqlite3* "$tmp"/package/LICENSE.md "$1"
