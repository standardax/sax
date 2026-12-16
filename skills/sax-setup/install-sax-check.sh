#!/bin/sh
# install-sax-check.sh: put a release's prebuilt sax-check at <sax>/.bin/sax-check. No Go needed.
#
#   sh <sax>/skills/sax-setup/install-sax-check.sh <sax>
#
# <sax> is a checkout of github.com/standardax/sax, and this script must be its own. The release
# is the highest tag in the checkout's skills/sax-setup/release-sums, which pins each release
# binary's SHA-256: the release's SHA256SUMS must list the pinned sum and the binary must match it,
# so a release asset replaced after the fact is refused. The release is never newer than the
# checkout's skills, nor older than the "min" release they need.
#
# Exit codes: 0 installed. 3 no binary to install (no pinned release for this platform, a failed
# download, no curl or sha256 tool): build from source instead. 4 the binary didn't match its
# pinned sum or SHA256SUMS: nothing was installed. 2 a usage error. Anything but 0 and 3 means
# stop: run nothing, and tell the person.
set -eu
LC_ALL=C
export LC_ALL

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
# The pins are the ones beside this script, which must be the checkout's own.
here=$(CDPATH='' cd -- "$(dirname -- "$0")" 2>/dev/null && pwd -P) || usage "can't find the script's folder"
[ "$here" = "$sax/skills/sax-setup" ] || usage "run the install-sax-check.sh of the checkout you name ($sax/skills/sax-setup)"
sums="$here/release-sums"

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

# release-sums: "<vX.Y.Z> <sha256> <binary>" lines (or "<vX.Y.Z.N>", a fix release), and
# "min <vX.Y.Z>", the oldest release these skills work with. Any other line but a blank one or a "#" comment is an error (exit 4).
[ -f "$sums" ] || no_binary "this checkout has no skills/sax-setup/release-sums"
pin=$(awk -v f="$asset" '
	function ver(t) { return t ~ /^v(0|[1-9][0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?)\.(0|[1-9][0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?)\.(0|[1-9][0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?)([.][1-9][0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?)?$/ }
	function key(t,   p) { split(substr(t, 2), p, "."); return sprintf("%09d%09d%09d%09d", p[1], p[2], p[3], p[4]) }
	NF == 0 || $1 ~ /^#/ { next }
	NF == 2 && $1 == "min" && ver($2) { if (min != "") { bad = "has two min lines"; exit } min = key($2); next }
	NF == 3 && ver($1) && $2 ~ /^[0-9a-f]+$/ && length($2) == 64 && $3 ~ /^sax-check-[a-z0-9]+-[a-z0-9]+$/ {
		if (seen[$1 " " $3]++) { bad = "pins " $3 " for " $1 " twice"; exit }
		if ($3 == f && key($1) > best) { best = key($1); tag = $1; sum = $2 }
		next
	}
	{ bad = "has a malformed line: " $0; exit }
	END {
		if (bad != "") { print "bad", bad; exit }
		if (tag == "") exit
		if (min != "" && best < min) { print "old", tag; exit }
		print "ok", tag, sum
	}' "$sums")
case "$pin" in
"bad "*)
	echo "install-sax-check: skills/sax-setup/release-sums ${pin#bad }; nothing installed" >&2
	exit 4
	;;
"old "*) no_binary "the newest pinned release, ${pin#old }, is older than these skills need" ;;
"ok "*) ;;
*) no_binary "skills/sax-setup/release-sums pins no release of $asset" ;;
esac
tag=$(printf '%s\n' "$pin" | awk '{ print $2 }')
want=$(printf '%s\n' "$pin" | awk '{ print $3 }')
case "$want" in *[!0-9a-f]* | '') exit 4 ;; esac
[ "${#want}" -eq 64 ] || exit 4

if [ -L "$sax/.bin" ] || [ -L "$sax/.bin/sax-check" ] || [ -d "$sax/.bin/sax-check" ]; then
	usage "$sax/.bin or $sax/.bin/sax-check is a link or a folder; move it away first"
fi
mkdir -p "$sax/.bin" || usage "$sax/.bin isn't a folder; move it away first"
stage=
tmp=$(mktemp -d) || no_binary "couldn't make a temporary folder"
trap 'rm -f "$tmp/SHA256SUMS" ${stage:+"$stage"}; rmdir "$tmp" 2>/dev/null || true' EXIT
trap 'exit 1' HUP INT TERM
stage=$(mktemp "$sax/.bin/.sax-check.XXXXXX") || no_binary "couldn't make a file in $sax/.bin"

# get <name> <file> downloads the release's <name> to <file>.
get() {
	curl -q -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 15 --max-time 600 --retry 2 \
		--max-filesize 268435456 -o "$2" "$repo/releases/download/$tag/$1" || no_binary "couldn't download $1 for $tag"
}

# The release's SHA256SUMS must name the binary on exactly one two-field line (a "*" before the
# name marks binary mode), with the pinned sum.
get SHA256SUMS "$tmp/SHA256SUMS"
listed=$(awk -v f="$asset" 'NF == 2 { n = $2; sub(/^\*/, "", n); if (n == f) print $1 }' "$tmp/SHA256SUMS" | tr 'A-F' 'a-f')
if [ "$(printf '%s\n' "$listed" | grep -c .)" -ne 1 ] || [ "$listed" != "$want" ]; then
	echo "install-sax-check: the SHA256SUMS of $tag doesn't list $asset once with the pinned sum $want; nothing installed" >&2
	exit 4
fi

# Downloaded straight to the stage beside its place, hashed there, and renamed onto it: the file
# checked is the file installed, and an interrupted install never leaves part of a binary.
get "$asset" "$stage"
out=$($sumcmd <"$stage") || no_binary "$sumcmd failed"
got=$(printf '%s\n' "$out" | awk '{ print $1 }' | tr 'A-F' 'a-f')
if [ "$got" != "$want" ]; then
	echo "install-sax-check: $asset from $tag doesn't match its pinned sum (want $want, got $got); nothing installed" >&2
	exit 4
fi

chmod 755 "$stage"
mv -f "$stage" "$sax/.bin/sax-check"
[ -x "$sax/.bin/sax-check" ] && [ ! -d "$sax/.bin/sax-check" ] || {
	echo "install-sax-check: $sax/.bin/sax-check isn't an executable file after the install" >&2
	exit 1
}
echo "installed sax-check $tag ($asset, sha256 $got) at $sax/.bin/sax-check"
echo "$tag is the newest release this checkout pins (git pull for a newer one). If sax-check refuses a flag these skills name, build from source instead."
