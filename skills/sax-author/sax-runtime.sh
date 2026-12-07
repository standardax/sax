#!/bin/bash
# sax-runtime.sh: installs a pinned, checksummed runtime or tool in a case's Prepare, for a codebase
# whose runtime the harness image lacks (the images have node 22, python 3.11 and no Go, uv or mise).
#
# Copy this file into the suite's World.SetupFiles directory and call it from Prepare, once per
# runtime, with the archive's URL and SHA-256 for each architecture you run on:
#
#   Prepare: [][]string{{"bash", "/setup/sax-runtime.sh", "uv",
#       "amd64", "https://github.com/astral-sh/uv/releases/download/<v>/uv-x86_64-unknown-linux-gnu.tar.gz", "<sha256>",
#       "arm64", "https://github.com/astral-sh/uv/releases/download/<v>/uv-aarch64-unknown-linux-gnu.tar.gz", "<sha256>"}},
#   Env: map[string]string{"PATH": "/tmp/runtimes/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
#
# It downloads the archive for this machine (through the run's proxy: Prepare's traffic), refuses it
# unless its SHA-256 matches, unpacks it into $SAX_RUNTIMES/<name> (default /tmp/runtimes), and
# links its programs (those in its bin/, else its top level) into $SAX_RUNTIMES/bin, which World.Env's
# PATH puts first: the agent, reference scripts and Grade find them. To install elsewhere, set SAX_RUNTIMES in the
# Prepare command itself ({"env", "SAX_RUNTIMES=/opt/rt", "bash", "/setup/sax-runtime.sh", ...}): World.Env
# refuses SAX_ names. A .tar.gz or .tgz is unpacked
# (one top-level folder is stripped); any other file is installed as the program <name>. /tmp isn't
# in the run's snapshots, so the run folder stays small and offline Exec doesn't see the install.
set -euo pipefail

usage() {
	echo "usage: sax-runtime.sh NAME ARCH URL SHA256 [ARCH URL SHA256]... (ARCH: amd64 or arm64)" >&2
	exit 2
}
[ $# -ge 4 ] && [ $((($# - 1) % 3)) -eq 0 ] || usage
name=$1
shift
case "$name" in
'' | */* | .*) echo "sax-runtime.sh: bad name $name" >&2; exit 2 ;;
esac
case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) echo "sax-runtime.sh: unsupported machine $(uname -m)" >&2; exit 2 ;;
esac
url="" sum=""
while [ $# -gt 0 ]; do
	if [ "$1" = "$arch" ]; then url=$2 sum=$3; fi
	shift 3
done
if [ -z "$url" ]; then
	echo "sax-runtime.sh: no archive given for $name on $arch" >&2
	exit 2
fi
case "$sum" in
*[!0-9a-f]* | '') echo "sax-runtime.sh: $name's SHA-256 must be 64 lowercase hex digits" >&2; exit 2 ;;
esac
[ ${#sum} -eq 64 ] || { echo "sax-runtime.sh: $name's SHA-256 must be 64 lowercase hex digits" >&2; exit 2; }

root=${SAX_RUNTIMES:-/tmp/runtimes}
dest=$root/$name
mkdir -p "$root/bin" "$root/.download"
file=$root/.download/$name
curl -fsSL --retry 3 -o "$file" "$url"
if ! echo "$sum  $file" | sha256sum -c --status -; then
	echo "sax-runtime.sh: $url doesn't match the SHA-256 given for $name; nothing installed" >&2
	rm -f "$file"
	exit 7
fi
rm -rf "$dest"
mkdir -p "$dest"
case "$url" in
*.tar.gz | *.tgz)
	list=$(tar -tzf "$file")
	tops=$(printf '%s\n' "$list" | cut -d/ -f1 | sort -u | wc -l)
	if [ "$tops" -eq 1 ] && printf '%s\n' "$list" | grep -q /; then
		tar -xzf "$file" -C "$dest" --strip-components=1
	else
		tar -xzf "$file" -C "$dest"
	fi
	;;
*)
	install -m 0755 "$file" "$dest/$name"
	;;
esac
rm -f "$file"
bins=$dest
[ -d "$dest/bin" ] && bins=$dest/bin
linked=0
for p in "$bins"/*; do
	if [ -f "$p" ] && [ -x "$p" ]; then
		ln -sf "$p" "$root/bin/$(basename "$p")"
		linked=$((linked + 1))
	fi
done
if [ "$linked" -eq 0 ]; then
	echo "sax-runtime.sh: $name has no programs in $bins" >&2
	exit 1
fi
echo "sax-runtime.sh: installed $name in $dest ($linked programs on $root/bin)"
