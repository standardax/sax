package configv2

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// The files that make a folder an app (§3): a case that copies one in is a build.
var appManifests = []string{"package.json", "pyproject.toml", "go.mod", "Gemfile", "composer.json"}

// The lockfiles V-PREPARE knows, with the command that installs from each.
var lockfiles = []struct{ file, cmd string }{
	{"package-lock.json", "[[npm, ci, --ignore-scripts, --no-audit, --no-fund]] (drop --ignore-scripts if a dependency builds native code)"},
	{"pnpm-lock.yaml", "[[pnpm, install, --frozen-lockfile, --ignore-scripts]]"},
	{"yarn.lock", "[[yarn, install, --frozen-lockfile, --ignore-scripts]]"},
	{"uv.lock", "[[uv, sync, --frozen]]"},
	{"poetry.lock", "[[poetry, install, --no-root]]"},
	{"go.sum", "[[go, mod, download]]"},
}

// resolve reads what the config names in its folder, never into the expansion: a starter
// repo's lockfile (V-PREPARE) and the app manifests setup files carry (V-REPO-EXERCISE).
func resolve(src *Source) Diagnostics {
	var d diags
	for _, c := range itemsOf(src.Root.Get("cases")) {
		if r := c.Get("repo"); r != nil && !c.Has("prepare") {
			name := text(r)
			if repoNameRE.MatchString(name) {
				for _, lf := range lockfiles {
					if regular(filepath.Join(src.Dir, "repo", name, lf.file)) {
						d.errAt(c, "V-PREPARE", fmt.Sprintf("repo/%s has %s and the case has no prepare", name, lf.file), "add prepare: "+lf.cmd)
						break
					}
				}
			}
		}
		if sf := c.Get("setup_files"); sf != nil && !c.Has("exercise") {
			dir := filepath.Join(src.Dir, filepath.FromSlash(text(sf)))
			entries, _ := os.ReadDir(dir)
			for _, en := range entries {
				name := en.Name()
				matched, _ := filepath.Match("requirements*.txt", name)
				if slices.Contains(appManifests, name) || matched {
					d.errAt(sf, "V-REPO-EXERCISE", fmt.Sprintf("the setup files hold %s: an app, which only an exercise can prove", name),
						"add exercise: run: (sax starts the app and tries it) or exercise: prompt: (judge-only)")
					break
				}
			}
		}
	}
	return d.result()
}

func regular(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}
