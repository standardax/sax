#!/bin/sh
# Installs one npm package from a lockfile, laid out as `npm install -g` lays it out: the package in
# /usr/local/lib/node_modules, its dependencies inside it, its commands linked into /usr/local/bin.
# npm ci takes every package's version and integrity from the lockfile, so a rebuild installs the
# same dependencies.
#
#   npm-install-locked.sh <dir holding package.json and package-lock.json> <package> <version> [npm ci flags]
set -eu
dir=$1 pkg=$2 ver=$3
shift 3
locked=$(node -p "require('$dir/package.json').dependencies['$pkg']")
if [ "$locked" != "$ver" ]; then
  echo "the lockfile is for $pkg@$locked, not $ver: make its lockfile for $ver first (make -C images lock-<image>)" >&2
  exit 1
fi
cd "$dir"
# shallow: only the package sits at the top of node_modules, and every dependency inside it
# (node_modules/<package>/node_modules), as a global install lays them out, so moving the package
# below moves its dependencies with it.
npm ci --install-strategy=shallow --omit=dev --no-audit --no-fund "$@"
# npm 10 doesn't record a package's libc in the lockfile, so npm ci also installs an optional
# package built for musl (a second copy of a native binary), which a fresh install skips on
# Debian's glibc: it's removed, as that install would never have added it.
node -e '
const fs = require("fs"), path = require("path");
const walk = (dir) => {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    if (!e.isDirectory()) continue;
    const p = path.join(dir, e.name);
    if (e.name.startsWith("@")) { walk(p); continue; }
    const f = path.join(p, "package.json");
    const j = fs.existsSync(f) ? JSON.parse(fs.readFileSync(f, "utf8")) : {};
    if (Array.isArray(j.libc) && !j.libc.includes("glibc")) {
      fs.rmSync(p, { recursive: true });
      console.log("removed " + j.name + " (for " + j.libc.join(", ") + ")");
      continue;
    }
    if (fs.existsSync(path.join(p, "node_modules"))) walk(path.join(p, "node_modules"));
  }
};
walk("node_modules");
'
mkdir -p "/usr/local/lib/node_modules/$(dirname "$pkg")"
mv "node_modules/$pkg" "/usr/local/lib/node_modules/$pkg"
node -e '
const p = require(process.argv[1] + "/package.json");
const bin = typeof p.bin === "string" ? { [p.name.split("/").pop()]: p.bin } : p.bin || {};
for (const [name, path] of Object.entries(bin)) console.log(name + " " + path);
' "/usr/local/lib/node_modules/$pkg" | while read -r name path; do
  ln -sf "../lib/node_modules/$pkg/${path#./}" "/usr/local/bin/$name"
  chmod +x "/usr/local/lib/node_modules/$pkg/${path#./}"
done
