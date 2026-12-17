#!/bin/sh
# go test -exec starts this before package initialization resolves log paths.
set -eu

root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
home="$root/home"
tmp="$root/tmp"
mkdir "$home" "$tmp"
export TMPDIR="$tmp" TMP="$tmp" TEMP="$tmp"
export HOME="$home" USERPROFILE="$home"
export XDG_CONFIG_HOME="$home/.config" XDG_DATA_HOME="$home/.local/share" XDG_CACHE_HOME="$home/.cache"
"$@"
