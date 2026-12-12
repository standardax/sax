#!/bin/sh
# install-sax-check.sh: put a release's prebuilt sax-check at <sax>/.bin/sax-check. No Go needed.
#
#   sh <sax>/skills/sax-setup/install-sax-check.sh <sax>
#
# <sax> is a checkout of github.com/standardax/sax. The release is the highest tag in the
# checkout's skills/sax-setup/release-sums, which pins each release binary's SHA-256: the binary
# must match that pinned sum and the release's own SHA256SUMS, so a release asset replaced after
# the fact is refused. The release is never newer than the checkout's skills.
#
# Exit codes: 0 installed. 3 no binary to install (no pinned release for this platform, a failed
# download, no curl or sha256 tool): build from source instead. 4 the binary didn't match its
# pinned sum or SHA256SUMS: nothing was installed. 2 a usage error. Anything but 0 and 3 means
# stop: run nothing, and tell the person.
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
[ "$#" -eq 1 ] && [ -n "$1" ] || usage "one argument, the sax checkout"
sax=$(CDPATH='' cd -- "$1" 2>/dev/null && pwd -P) || usage "$1 isn't a folder"
[ "$(sed -n 1p "$sax/go.mod" 2>/dev/null)" = "module github.com/standardax/sax" ] ||
	usage "$sax isn't a checkout of github.com/standardax/sax"
sums="$sax/skills/sax-setup/release-sums"

for tool in curl awk; do
	command -v "$tool" >/dev/null 2>&1 || no_binary "$tool isn't installed"
done
if command -v sha256sum >/dev/null 2>&1; then
	sumcmd="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
	sumcmd="shasum -a 256"
else
	no_binary "neither sha256sum nor shasum is installed, so a download can't be checked"
fi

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

# The highest release pinned for this binary: lines "<vX.Y.Z> <64 hex> <binary>"; anything else,
# comments included, is skipped.
[ -f "$sums" ] || no_binary "this checkout has no skills/sax-setup/release-sums"
pin=$(awk -v f="$asset" 'NF == 3 && $3 == f && $1 ~ /^v[0-9]+\.[0-9]+\.[0-9]+$/ && $2 ~ /^[0-9a-f]+$/ && length($2) == 64 {
	v = substr($1, 2); split(v, p, ".")
	print p[1] + 0, p[2] + 0, p[3] + 0, $1, $2
}' "$sums" | sort -k1,1n -k2,2n -k3,3n | tail -n 1)
[ -n "$pin" ] || no_binary "skills/sax-setup/release-sums pins no release of $asset"
tag=$(printf '%s\n' "$pin" | awk '{ print $4 }')
want=$(printf '%s\n' "$pin" | awk '{ print $5 }')
if [ "$(awk -v f="$asset" -v t="$tag" 'NF == 3 && $1 == t && $3 == f' "$sums" | wc -l)" -ne 1 ]; then
	echo "install-sax-check: skills/sax-setup/release-sums pins $asset for $tag more than once; nothing installed" >&2
	exit 4
fi

mkdir -p "$sax/.bin" || no_binary "couldn't make $sax/.bin"
if [ -d "$sax/.bin/sax-check" ] || [ -L "$sax/.bin/sax-check" ]; then
	usage "$sax/.bin/sax-check is a folder or a link; move it away first"
fi
tmp=$(mktemp -d) || no_binary "couldn't make a temporary folder"
stage=$(mktemp "$sax/.bin/.sax-check.XXXXXX") || no_binary "couldn't make a file in $sax/.bin"
trap 'rm -f "$tmp/$asset" "$tmp/SHA256SUMS" "$stage"; rmdir "$tmp" 2>/dev/null || true' EXIT
trap 'exit 1' HUP INT TERM

get() {
	curl -q -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 15 --max-time 600 --retry 2 \
		-o "$tmp/$1" "$repo/releases/download/$tag/$1" || no_binary "couldn't download $1 for $tag"
}

# The release's SHA256SUMS must name the binary on exactly one two-field line (a "*" before the
# name marks binary mode), with the pinned sum.
get SHA256SUMS
listed=$(awk -v f="$asset" 'NF == 2 { n = $2; sub(/^\*/, "", n); if (n == f) print $1 }' "$tmp/SHA256SUMS" | tr 'A-F' 'a-f')
if [ "$(printf '%s\n' "$listed" | grep -c .)" -ne 1 ] || [ "$listed" != "$want" ]; then
	echo "install-sax-check: the SHA256SUMS of $tag doesn't list $asset once with the pinned sum $want; nothing installed" >&2
	exit 4
fi

get "$asset"
out=$($sumcmd <"$tmp/$asset") || no_binary "$sumcmd failed"
got=$(printf '%s\n' "$out" | awk '{ print $1 }' | tr 'A-F' 'a-f')
if [ "$got" != "$want" ]; then
	echo "install-sax-check: $asset from $tag doesn't match its pinned sum (want $want, got $got); nothing installed" >&2
	exit 4
fi

# Staged beside its place and renamed onto it, so an interrupted install never leaves part of a
# binary at .bin/sax-check.
cp "$tmp/$asset" "$stage"
chmod 755 "$stage"
mv -f "$stage" "$sax/.bin/sax-check"
[ -x "$sax/.bin/sax-check" ] && [ ! -d "$sax/.bin/sax-check" ] || {
	echo "install-sax-check: $sax/.bin/sax-check isn't an executable file after the install" >&2
	exit 1
}
echo "installed sax-check $tag ($asset, sha256 $got) at $sax/.bin/sax-check"
echo "If sax-check refuses a flag these skills name, this checkout is newer than $tag: build from source instead."
