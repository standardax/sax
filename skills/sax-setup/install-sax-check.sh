#!/bin/sh
# install-sax-check.sh: put a release's prebuilt sax-check at <sax>/.bin/sax-check, checked against
# the release's SHA256SUMS first. No Go needed.
#
#   sh <sax>/skills/sax-setup/install-sax-check.sh <sax>
#
# <sax> is a checkout of github.com/standardax/sax. The release is the highest vX.Y.Z tag in its
# history (a clone without tags, such as a shallow one, asks its origin for the newest), so the
# binary is no newer than the skills beside it.
#
# Exit codes: 0 installed. 3 no binary to install (no release, none for this platform, a failed
# download, no curl or sha256 tool): build from source instead. 4 the checksum didn't match, or
# SHA256SUMS didn't name the binary exactly once: nothing was installed. 2 a usage error. Anything
# but 0 and 3 means stop: run nothing, and tell the person.
set -eu

repo="https://github.com/standardax/sax"

usage() {
	echo "install-sax-check: $1" >&2
	echo "usage: sh install-sax-check.sh <sax checkout>" >&2
	exit 2
}
no_binary() {
	echo "install-sax-check: $1; build from source instead" >&2
	exit 3
}
[ "$#" -eq 1 ] || usage "one argument, the sax checkout"
sax=$(cd -- "$1" 2>/dev/null && pwd) || usage "$1 isn't a folder"
[ -e "$sax/.git" ] && [ "$(sed -n 1p "$sax/go.mod" 2>/dev/null)" = "module github.com/standardax/sax" ] ||
	usage "$sax isn't a checkout of github.com/standardax/sax"

for tool in git curl awk; do
	command -v "$tool" >/dev/null 2>&1 || no_binary "$tool isn't installed"
done
if command -v sha256sum >/dev/null 2>&1; then
	sumcmd="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
	sumcmd="shasum -a 256"
else
	no_binary "neither sha256sum nor shasum is installed, so a download can't be checked"
fi

# newest reads release tags (vX.Y.Z, one a line) and prints the highest, or nothing.
semver='^v[0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*$'
newest() {
	grep -E "$semver" | sed 's/^v//' | sort -t. -k1,1n -k2,2n -k3,3n | tail -n 1 | sed 's/^./v&/'
}
tag=$(git -C "$sax" tag --merged HEAD --list 'v[0-9]*' 2>/dev/null | newest || true)
if [ -z "$tag" ]; then
	tag=$(git -C "$sax" ls-remote --tags --refs origin 'v*' 2>/dev/null |
		sed -n 's|^[0-9a-f]*[[:space:]]*refs/tags/||p' | newest || true)
fi
printf '%s\n' "$tag" | grep -Eq "$semver" || no_binary "no release tag in $sax or its origin"

case "$(uname -s)" in
Darwin) os=darwin ;;
Linux) os=linux ;;
*) no_binary "no release binary for $(uname -s): sax runs on macOS and Linux only" ;;
esac
case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) no_binary "no release binary for $(uname -m)" ;;
esac
asset="sax-check-$os-$arch"

tmp=$(mktemp -d) || no_binary "couldn't make a temporary folder"
stage="$sax/.bin/.sax-check.download"
trap 'rm -f "$tmp/$asset" "$tmp/SHA256SUMS" "$stage"; rmdir "$tmp" 2>/dev/null || true' EXIT
trap 'exit 1' HUP INT TERM

get() {
	curl -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 -o "$tmp/$1" "$repo/releases/download/$tag/$1" ||
		no_binary "couldn't download $1 for $tag"
}

# SHA256SUMS first: the sum on the one two-field line naming the asset exactly (a "*" before the
# name marks binary mode).
get SHA256SUMS
want=$(awk -v f="$asset" 'NF == 2 { n = $2; sub(/^\*/, "", n); if (n == f) print $1 }' "$tmp/SHA256SUMS")
if [ "$(printf '%s\n' "$want" | grep -c .)" -ne 1 ] || ! printf '%s\n' "$want" | grep -Eq '^[0-9a-fA-F]{64}$'; then
	echo "install-sax-check: SHA256SUMS for $tag doesn't name $asset exactly once with a sum; nothing installed" >&2
	exit 4
fi
want=$(printf '%s' "$want" | tr 'A-F' 'a-f')

get "$asset"
out=$($sumcmd <"$tmp/$asset") || no_binary "$sumcmd failed"
got=$(printf '%s\n' "$out" | awk '{ print $1 }' | tr 'A-F' 'a-f')
if ! printf '%s\n' "$got" | grep -Eq '^[0-9a-f]{64}$' || [ "$got" != "$want" ]; then
	echo "install-sax-check: $asset from $tag doesn't match SHA256SUMS (want $want, got $got); nothing installed" >&2
	exit 4
fi

# Staged beside its place and renamed onto it, so an interrupted install never leaves part of a
# binary at .bin/sax-check.
mkdir -p "$sax/.bin"
cp "$tmp/$asset" "$stage"
chmod 755 "$stage"
mv -f "$stage" "$sax/.bin/sax-check"
echo "installed sax-check $tag ($asset, sha256 $got) at $sax/.bin/sax-check"

head=$(git -C "$sax" rev-parse HEAD 2>/dev/null || true)
at=$(git -C "$sax" rev-parse -q --verify "refs/tags/$tag^{commit}" 2>/dev/null || true)
if [ -n "$head" ] && [ "$head" != "$at" ]; then
	echo "note: this checkout isn't at $tag. If sax-check refuses a flag the skills name, run: git -C $sax checkout $tag"
fi
