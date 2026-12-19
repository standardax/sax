#!/bin/sh
# install-sax-check.sh: put a release's prebuilt sax and sax-check (its old name, which sax-fix still
# runs) at <sax>/.bin/sax and <sax>/.bin/sax-check. No Go needed.
#
#   sh <sax>/skills/sax-setup/install-sax-check.sh <sax>
#
# <sax> is a checkout of github.com/standardax/sax, and this script must be its own. The release
# is the highest tag in the checkout's skills/sax-setup/release-sums, which pins each release
# binary's SHA-256: the release's SHA256SUMS must list the pinned sum and the binary must match it,
# so a release asset replaced after the fact is refused. The release is never newer than the
# checkout's skills, nor older than the "min" release they need.
#
# Exit codes: 0 both installed. 3 nothing to install (no pinned release for this platform, a
# release without the sax binary, a failed download, no curl or sha256 tool): build from source
# instead. 4 a binary didn't match its pinned sum or SHA256SUMS: nothing was installed. 2 a usage
# error. 1 an installed file isn't an executable file afterwards. Anything but 0 and 3 means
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

# release-sums: "<vX.Y.Z> <sha256> <binary>" lines (sax-<os>-<arch> and sax-check-<os>-<arch>;
# sax-check's lines choose the release, which must pin sax too), and "min <vX.Y.Z>", the oldest
# release these skills work with. Any other line but a blank one or a "#" comment is an error (exit 4).
[ -f "$sums" ] || no_binary "this checkout has no skills/sax-setup/release-sums"
pin=$(awk -v f="$asset" '
	function ver(t) { return t ~ /^v(0|[1-9][0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?)\.(0|[1-9][0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?)\.(0|[1-9][0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?[0-9]?)$/ }
	function key(t,   p) { split(substr(t, 2), p, "."); return sprintf("%09d%09d%09d", p[1], p[2], p[3]) }
	NF == 0 || $1 ~ /^#/ { next }
	NF == 2 && $1 == "min" && ver($2) { if (min != "") { bad = "has two min lines"; exit } min = key($2); next }
	NF == 3 && ver($1) && $2 ~ /^[0-9a-f]+$/ && length($2) == 64 && $3 ~ /^sax(-check)?-[a-z0-9]+-[a-z0-9]+$/ {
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

# The same release's sax binary: sax-<os>-<arch>, pinned beside sax-check for this tag. A release without it is older
# than these skills (their commands are sax's), so there's nothing to install: build from source instead.
sax_asset="sax-$os-$arch"
sax_want=$(awk -v f="$sax_asset" -v t="$tag" 'NF == 3 && $1 == t && $3 == f { print $2 }' "$sums")
[ -n "$sax_want" ] || no_binary "skills/sax-setup/release-sums pins no $sax_asset for $tag"
case "$sax_want" in *[!0-9a-f]*) exit 4 ;; esac
[ "${#sax_want}" -eq 64 ] || exit 4

for b in sax sax-check; do
	if [ -L "$sax/.bin" ] || [ -L "$sax/.bin/$b" ] || [ -d "$sax/.bin/$b" ]; then
		usage "$sax/.bin or $sax/.bin/$b is a link or a folder; move it away first"
	fi
done
mkdir -p "$sax/.bin" || usage "$sax/.bin isn't a folder; move it away first"
stage=
sax_stage=
tmp=$(mktemp -d) || no_binary "couldn't make a temporary folder"
trap 'rm -f "$tmp/SHA256SUMS" ${stage:+"$stage"} ${sax_stage:+"$sax_stage"}; rmdir "$tmp" 2>/dev/null || true' EXIT
trap 'exit 1' HUP INT TERM
stage=$(mktemp "$sax/.bin/.sax-check.XXXXXX") || no_binary "couldn't make a file in $sax/.bin"
sax_stage=$(mktemp "$sax/.bin/.sax.XXXXXX") || no_binary "couldn't make a file in $sax/.bin"

# get <name> <file> downloads the release's <name> to <file>.
get() {
	curl -q -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 15 --max-time 600 --retry 2 \
		--max-filesize 268435456 -o "$2" "$repo/releases/download/$tag/$1" || no_binary "couldn't download $1 for $tag"
}

# The release's SHA256SUMS must name each binary on exactly one two-field line (a "*" before the
# name marks binary mode), with the pinned sum.
get SHA256SUMS "$tmp/SHA256SUMS"
listed() {
	l=$(awk -v f="$1" 'NF == 2 { n = $2; sub(/^\*/, "", n); if (n == f) print $1 }' "$tmp/SHA256SUMS" | tr 'A-F' 'a-f')
	if [ "$(printf '%s\n' "$l" | grep -c .)" -ne 1 ] || [ "$l" != "$2" ]; then
		echo "install-sax-check: the SHA256SUMS of $tag doesn't list $1 once with the pinned sum $2; nothing installed" >&2
		exit 4
	fi
}
listed "$asset" "$want"
listed "$sax_asset" "$sax_want"

# Each is downloaded straight to its stage beside its place and hashed there; only once both match are they renamed
# onto their places: the file checked is the file installed, and a failed check or an interrupted download leaves
# neither binary changed. A rename that fails after the first (rare: the stages sit beside their places) is said,
# exit 1, as a mixed install to redo.
check() {
	out=$($sumcmd <"$2") || no_binary "$sumcmd failed"
	got=$(printf '%s\n' "$out" | awk '{ print $1 }' | tr 'A-F' 'a-f')
	if [ "$got" != "$3" ]; then
		echo "install-sax-check: $1 from $tag doesn't match its pinned sum (want $3, got $got); nothing installed" >&2
		exit 4
	fi
}
get "$asset" "$stage"
check "$asset" "$stage" "$want"
get "$sax_asset" "$sax_stage"
check "$sax_asset" "$sax_stage" "$sax_want"

chmod 755 "$stage" "$sax_stage"
# No signal between the two renames: an interrupt there would leave one release's sax beside
# another's sax-check.
trap '' HUP INT TERM
mv -f "$sax_stage" "$sax/.bin/sax"
sax_stage=
mv -f "$stage" "$sax/.bin/sax-check" || {
	echo "install-sax-check: installed sax $tag but couldn't put sax-check in place: run this script again" >&2
	exit 1
}
stage=
trap 'exit 1' HUP INT TERM
for b in sax sax-check; do
	[ -x "$sax/.bin/$b" ] && [ ! -d "$sax/.bin/$b" ] || {
		echo "install-sax-check: $sax/.bin/$b isn't an executable file after the install" >&2
		exit 1
	}
done
echo "installed sax $tag ($sax_asset, sha256 $sax_want) at $sax/.bin/sax"
echo "installed sax-check $tag ($asset, sha256 $want) at $sax/.bin/sax-check"
echo "$tag is the newest release this checkout pins (git pull for a newer one). If sax refuses a flag these skills name, build from source instead."
