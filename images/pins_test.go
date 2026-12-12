package images

import (
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/chat"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
)

// value is the default a Makefile line `name ?= value` or a Dockerfile line `ARG name=value` gives.
func value(t *testing.T, file, re string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)` + re).FindSubmatch(b)
	if m == nil {
		t.Fatalf("%s: no match for %s", file, re)
	}
	return strings.TrimSpace(string(m[1]))
}

// The browser's Chromium is pinned by version and by a snapshot of Debian's security archive that
// holds it (the live archive keeps only the current build, so a version pin alone stops building
// once the next one is out), the same in the Makefile and the Dockerfile, and installed from that
// snapshot.
func TestBrowserChromiumPinnedBySnapshot(t *testing.T) {
	for _, name := range []string{"CHROMIUM_VERSION", "CHROMIUM_SNAPSHOT"} {
		mk := value(t, "Makefile", `^`+name+` \?= (.+)$`)
		df := value(t, "browser/Dockerfile", `^ARG `+name+`=(.+)$`)
		if mk == "" || mk != df {
			t.Errorf("%s: Makefile %q, Dockerfile %q", name, mk, df)
		}
	}
	if snap := value(t, "Makefile", `^CHROMIUM_SNAPSHOT \?= (.+)$`); !regexp.MustCompile(`^\d{8}T\d{6}Z$`).MatchString(snap) {
		t.Errorf("snapshot %q isn't a snapshot.debian.org timestamp", snap)
	}
	b, err := os.ReadFile("browser/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "snapshot.debian.org/archive/debian-security/${CHROMIUM_SNAPSHOT} bookworm-security") {
		t.Error("the Dockerfile doesn't install Chromium from the snapshot")
	}
}

// The release workflow publishes the images a cloud backend pulls that carry no proprietary agent CLI (the
// Makefile's PUBLISH_IMAGES), to the public registry the Modal backend defaults to, and can't publish on its own: a
// person starts it by hand, and only on a release tag in the public repository.
func TestReleaseWorkflow(t *testing.T) {
	b, err := os.ReadFile("../.github/workflows/release-images.yml")
	if err != nil {
		t.Fatal(err)
	}
	wf := string(b)
	push := strings.Fields(value(t, "Makefile", `^PUSH_IMAGES = (.+)$`))
	publish := strings.Fields(value(t, "Makefile", `^PUBLISH_IMAGES = (.+)$`))
	want := "image: [" + strings.Join(publish, ", ") + "]"
	for _, job := range []string{"build", "manifest"} {
		text := wf[strings.Index(wf, "\n  "+job+":\n")+1:]
		if j := regexp.MustCompile(`\n  [\w-]+:\n`).FindStringIndex(text[1:]); j != nil {
			text = text[:j[0]+1]
		}
		if n := strings.Count(text, "image: ["); n != 1 || !strings.Contains(text, want) {
			t.Errorf("the %s job's image list isn't PUBLISH_IMAGES (%q)", job, want)
		}
	}
	// The images carrying a proprietary agent CLI are built by users, never published, until a
	// license review allows redistributing them (docs/guarantees.md, "Release bar"). Both sets are
	// exact: what's published is an allowlist of images whose contents are open source or sax's
	// own (Codex's CLI is Apache-2.0, OpenCode's and Pi's MIT), so publishing a new image, or one
	// of the three, is a deliberate change here.
	if !slices.Equal(publish, []string{"codex", "opencode", "pi", "chat", "proxy-base", "fake-oauth"}) {
		t.Errorf("PUBLISH_IMAGES is %q: every image published must be cleared for redistribution here", publish)
	}
	var unpublished []string
	for _, p := range push {
		if !slices.Contains(publish, p) {
			unpublished = append(unpublished, p)
		}
	}
	for _, p := range publish {
		if !slices.Contains(push, p) {
			t.Errorf("PUBLISH_IMAGES has %s, which isn't in PUSH_IMAGES", p)
		}
	}
	slices.Sort(unpublished)
	if !slices.Equal(unpublished, []string{"agy", "claude-code", "cursor"}) {
		t.Errorf("the images not published are %q, want exactly agy, claude-code and cursor (their CLIs are proprietary)", unpublished)
	}
	// A registry lookup is "not published" only when the registry says not found. GHCR answers a
	// package never pushed with not found, to the release job's token; a denial (403, DENIED) means
	// something else and stops the job, so it can never read as absent and republish a tag.
	absent := regexp.MustCompile(`elif grep -qE '([^']*)' inspect.err; then\n\s*echo "published=false"`).FindAllStringSubmatch(wf, -1)
	if len(absent) != 2 || strings.Count(wf, "published=false") != 2 {
		t.Errorf("want each job's not-published pattern, and no other way to read a lookup as not published (%d patterns, %d writes)", len(absent), strings.Count(wf, "published=false"))
	}
	for _, m := range absent {
		if p := strings.ToLower(m[1]); strings.Contains(p, "denied") || strings.Contains(p, "403") || strings.Contains(p, "forbidden") || strings.Contains(p, "401") || strings.Contains(p, "unauthorized") {
			t.Errorf("a denied lookup reads as not published: %q", m[1])
		}
	}
	if reg := value(t, "Makefile", `^REGISTRY \?= (.+)$`); !strings.Contains(wf, "REGISTRY: "+reg+"\n") || reg != "ghcr.io/standardax" {
		t.Errorf("registry: Makefile %q, the workflow doesn't push to it or it isn't the public one", reg)
	}
	on := regexp.MustCompile(`(?ms)^on:\n(.*?)\n\S`).FindStringSubmatch(wf)
	if on == nil || strings.TrimSpace(on[1]) != "workflow_dispatch:" {
		t.Errorf("the workflow must start only by hand (on: workflow_dispatch), got %q", on)
	}
	guard := "if: github.repository == 'standardax/sax' && github.event.repository.visibility == 'public' && startsWith(github.ref, 'refs/tags/v')"
	jobs := regexp.MustCompile(`(?m)^  [\w-]+:\n`).FindAllString(wf[strings.Index(wf, "\njobs:\n"):], -1)
	if strings.Count(wf, "    "+guard) != len(jobs) || len(jobs) != 4 {
		t.Errorf("every job must be guarded by %q (%d jobs: %q)", guard, len(jobs), jobs)
	}
	// Nothing is built until ci.yml passes on the tag's commit: the ci job calls it, and the build
	// needs the ci job.
	if !strings.Contains(wf, "  ci:\n    "+guard+"\n    uses: ./.github/workflows/ci.yml\n") || !strings.Contains(wf, "  build:\n    needs: ci\n") {
		t.Error("the build job doesn't need a ci job that runs .github/workflows/ci.yml")
	}
	if ci, err := os.ReadFile("../.github/workflows/ci.yml"); err != nil || !regexp.MustCompile(`(?m)^  workflow_call:$`).Match(ci) {
		t.Errorf("ci.yml can't be called by the release workflow (on: workflow_call): %v", err)
	}
	// The guard's prefix lets any tag starting with v through: the build job's first step refuses
	// one that isn't vMAJOR.MINOR.PATCH, and the manifest job needs the build.
	tagCheck := `[[ "$GITHUB_REF_NAME" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || {`
	buildJob := wf[strings.Index(wf, "\n  build:\n"):]
	if i := strings.Index(buildJob, tagCheck); i < 0 || i > strings.Index(buildJob, "uses: actions/checkout") || !strings.Contains(wf, "    needs: build\n") {
		t.Error("the build job doesn't refuse a tag that isn't vMAJOR.MINOR.PATCH before anything else, or the manifest job doesn't need it")
	}
	// The binaries job builds after ci.yml passes, refuses a tag that isn't a release first, can't
	// write to the repository or the registry, builds twice and compares, and only uploads this run's
	// artifact.
	bins := wf[strings.Index(wf, "\n  binaries:\n"):strings.Index(wf, "\n  build:\n")]
	if !strings.Contains(bins, "  binaries:\n    needs: ci\n") || !strings.Contains(bins, "    permissions:\n      contents: read\n    steps:") ||
		strings.Contains(bins, "write") || !strings.Contains(bins, "binaries \"$GITHUB_REF_NAME\" dist -reproduce") {
		t.Error("the binaries job isn't after ci, read-only, and built twice")
	}
	if i := strings.Index(bins, tagCheck); i < 0 || i > strings.Index(bins, "uses: actions/checkout") {
		t.Error("the binaries job doesn't refuse a tag that isn't vMAJOR.MINOR.PATCH before anything else")
	}
	for _, s := range []string{"make -C images scan-${{ matrix.image }}", "linux/amd64", "linux/arm64"} {
		if !strings.Contains(wf, s) {
			t.Errorf("the workflow doesn't have %q", s)
		}
	}
	if strings.Index(wf, "scan-${{ matrix.image }}") > strings.Index(wf, "docker push") {
		t.Error("the workflow pushes before it scans")
	}
	// A version is published once: each job asks the registry first, a build job builds, scans,
	// pushes and hands on its digest only when the version is absent, and the manifest job checks a
	// published version (tools/imageindex) rather than writing it, and makes a new one from the
	// pushed digests, never from the per-platform tags.
	build := wf[strings.Index(wf, "\n  build:\n"):strings.Index(wf, "\n  manifest:\n")]
	manifest := wf[strings.Index(wf, "\n  manifest:\n"):]
	gate := "if: steps.published.outputs.published == 'false'"
	for _, job := range []struct{ name, text string }{{"build", build}, {"manifest", manifest}} {
		check := strings.Index(job.text, "id: published")
		if check < 0 || strings.Count(job.text, "imagetools inspect --raw \"$ref\"") == 0 {
			t.Errorf("the %s job doesn't ask the registry whether the version is published", job.name)
		}
		for _, step := range []string{"make -C images scan-", "docker push", "actions/upload-artifact", "actions/download-artifact", "imagetools create"} {
			i := strings.Index(job.text, step)
			if i < 0 {
				continue
			}
			stepStart := strings.LastIndex(job.text[:i], "\n      - ")
			stepEnd := len(job.text)
			if n := strings.Index(job.text[i:], "\n      - "); n >= 0 {
				stepEnd = i + n
			}
			if i < check || !strings.Contains(job.text[stepStart:stepEnd], gate) {
				t.Errorf("the %s job's %q isn't after the published check and gated on it", job.name, step)
			}
		}
	}
	if !strings.Contains(build, "if-no-files-found: error") || strings.Count(manifest, "name: digest-${{ matrix.image }}-") != 2 {
		t.Error("each platform's digest isn't handed from build to manifest by a named artifact that must exist")
	}
	create := manifest[strings.Index(manifest, "imagetools create"):]
	create = create[:strings.Index(create, "\"${sources[@]}\"")]
	if strings.Contains(create, "-amd64") || strings.Contains(create, "-arm64") || !strings.Contains(manifest, `sources+=("$repo@$pushed")`) ||
		!strings.Contains(manifest, `[[ "$pushed" =~ ^sha256:[0-9a-f]{64}$ ]]`) {
		t.Error("the version's tag isn't made from the pushed digests alone")
	}
	// Each platform's image is checked built for that platform, read by its digest, before the
	// version's tag is made from it.
	cfg := strings.Index(manifest, `docker buildx imagetools inspect --format '{{json .Image}}' "$repo@$image" > "config-$arch.json"`)
	chk := strings.Index(manifest, `go run ./tools/imageindex config "linux/$arch" < "config-$arch.json"`)
	if cfg < 0 || chk < cfg || chk > strings.Index(manifest, "imagetools create") {
		t.Error("an image's platform isn't checked from its configuration before the version's tag is made")
	}
	if !strings.Contains(manifest, "go run ./tools/imageindex verify -source \"$SOURCE\" < index.json") ||
		!strings.Contains(manifest, "go run ./tools/imageindex verify -source \"$SOURCE\" -revision \"$GITHUB_SHA\" -version \"$GITHUB_REF_NAME\" -want \"$want\" < index.json") {
		t.Error("a published version isn't checked before reuse, or a new one after it's made")
	}
	if !regexp.MustCompile(`(?m)^concurrency:\n  # .*\n  group: release-images\n  cancel-in-progress: false$`).MatchString(wf) {
		t.Error("releases don't run one at a time (one concurrency group, whatever the tag)")
	}
	// No token is on disk while an image builds: the check logs out before the build.
	if i, j := strings.Index(build, "docker logout ghcr.io"), strings.Index(build, "make -C images scan-"); i < 0 || i > j {
		t.Error("the build job is logged in while it builds")
	}
}

// agy's tarball is pinned in the Makefile, per platform, by URL and SHA-512 for the version the
// Makefile builds: the build never reads the checksum from the live manifest it would take the
// URL from (which lists only the latest version), so the pinned version builds after it moves.
func TestAgyPinnedByChecksum(t *testing.T) {
	ver := value(t, "Makefile", `^AGY_VERSION \?= (.+)$`)
	if pinned := value(t, "Makefile", `^AGY_PINNED_VERSION = (.+)$`); pinned != ver {
		t.Errorf("AGY_VERSION %q, but the pins are for %q", ver, pinned)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		url := value(t, "Makefile", `^AGY_URL_`+arch+` = (.+)$`)
		if !strings.HasPrefix(url, "https://") || !strings.Contains(url, "/"+ver+"-") {
			t.Errorf("%s: URL %q isn't https or not for %s", arch, url, ver)
		}
		if sum := value(t, "Makefile", `^AGY_SHA512_`+arch+` = (.+)$`); !regexp.MustCompile(`^[0-9a-f]{128}$`).MatchString(sum) {
			t.Errorf("%s: SHA-512 %q", arch, sum)
		}
	}
	b, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	recipe := regexp.MustCompile(`(?ms)^agy:\n(.*?)\n\n`).FindSubmatch(b)
	if recipe == nil || strings.Contains(string(recipe[1]), "AGY_MANIFESTS") || strings.Contains(string(recipe[1]), "curl") {
		t.Errorf("the agy target reads the manifest: %q", recipe)
	}
}

// Every base image is pinned by digest, so two builds of one tag start from the same bytes.
func TestBaseImagesPinnedByDigest(t *testing.T) {
	files, err := filepath.Glob("*/Dockerfile")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	from := regexp.MustCompile(`(?m)^FROM\s+(\S+)`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range from.FindAllSubmatch(b, -1) {
			if !regexp.MustCompile(`@sha256:[0-9a-f]{64}$`).Match(m[1]) {
				t.Errorf("%s: FROM %s isn't pinned by digest", f, m[1])
			}
		}
	}
}

// The files sax's Dockerfiles copy into a harness image stay there, where the agent can read them:
// they don't say the agent is in a sandbox,
// observed or measured, nor name sax (their comments live in the Dockerfiles). install-tools.sh
// is removed once it has run.
func TestCopiedFilesDontTellTheAgent(t *testing.T) {
	files, err := filepath.Glob("*/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	copyLine := regexp.MustCompile(`(?m)^COPY\s+(--from=(\S+)\s+)?(\S+)\s+\S+$`)
	tells := regexp.MustCompile(`(?i)\bsax\b|standardax|sandbox|internal/|\bthe run\b|measur|observed`)
	seen := map[string]bool{}
	for _, f := range files {
		// The sidecars' images: the agent never runs in them.
		if d := filepath.Dir(f); d == "browser" || d == "fake-oauth" || d == "proxy" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range copyLine.FindAllStringSubmatch(string(b), -1) {
			src := filepath.Join(filepath.Dir(f), m[3])
			switch m[2] {
			case "common":
				src = filepath.Join("common", m[3])
			case "":
			default:
				continue // another stage's output
			}
			if seen[src] || m[3] == "install-tools.sh" || strings.HasPrefix(m[3], "go.") || strings.Contains(m[3], "/") {
				continue
			}
			seen[src] = true
			text, err := os.ReadFile(src)
			if err != nil {
				t.Errorf("%s copies %s: %v", f, src, err)
				continue
			}
			for i, l := range strings.Split(string(text), "\n") {
				if loc := tells.FindStringIndex(l); loc != nil {
					t.Errorf("%s:%d tells the agent %q: %s", src, i+1, l[loc[0]:loc[1]], strings.TrimSpace(l))
				}
			}
		}
	}
	if len(seen) < 4 {
		t.Errorf("found only %v copied files", seen)
	}
}

// The runner's default images are the tags the Makefile builds, and the docker tests check those:
// a bump of IMAGE_REV, a harness's version or a sidecar's tag moves all three together.
func TestRunnerImagesAreTheMakefiles(t *testing.T) {
	rev := value(t, "Makefile", `^IMAGE_REV \?= (.+)$`)
	want := map[string]string{
		"claude-code": "sax/claude-code:" + value(t, "Makefile", `^CLAUDE_CODE_VERSION \?= (.+)$`) + "-" + rev,
		"codex":       "sax/codex:" + value(t, "Makefile", `^CODEX_VERSION \?= (.+)$`) + "-" + rev,
		"agy":         "sax/agy:" + value(t, "Makefile", `^AGY_VERSION \?= (.+)$`) + "-" + rev,
		"opencode":    "sax/opencode:" + value(t, "Makefile", `^OPENCODE_VERSION \?= (.+)$`) + "-" + rev,
		"pi":          "sax/pi:" + value(t, "Makefile", `^PI_VERSION \?= (.+)$`) + "-" + rev,
		"cursor":      "sax/cursor:" + value(t, "Makefile", `^CURSOR_VERSION \?= (.+)$`) + "-" + rev,
	}
	for name, img := range want {
		if got := harness.DefaultsOf(name).Image; got != img {
			t.Errorf("%s: the runner's default %q, the Makefile builds %q", name, got, img)
		}
	}
	for got, tag := range map[string]string{
		chat.Image:                "sax/chat:" + value(t, "Makefile", `^CHAT_TAG \?= (.+)$`),
		runner.BrowserImage:       "sax/browser:" + value(t, "Makefile", `^BROWSER_TAG \?= (.+)$`),
		runner.FakeOAuthImage:     "sax/fake-oauth:" + value(t, "Makefile", `^FAKE_OAUTH_TAG \?= (.+)$`),
		sandbox.DefaultProxyImage: "sax/proxy-base:" + value(t, "Makefile", `^PROXY_BASE_TAG \?= (.+)$`),
	} {
		if got != tag {
			t.Errorf("the runner's %q, the Makefile builds %q", got, tag)
		}
	}
	b, err := os.ReadFile("images_docker_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, img := range append(slices.Collect(maps.Values(want)), chat.Image) {
		if !strings.Contains(string(b), `"`+img+`"`) {
			t.Errorf("images_docker_test.go doesn't check %s", img)
		}
	}
}

// Every workflow runs actions pinned by full commit SHA (a moved tag can't change what runs), each
// with its version in a comment; a workflow of this repository is called by its path.
func TestWorkflowActionsPinnedBySHA(t *testing.T) {
	files, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil || len(files) < 2 {
		t.Fatal(files, err)
	}
	pinned := regexp.MustCompile(`^[\w.-]+/[\w.-]+@[0-9a-f]{40}$`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		uses := regexp.MustCompile(`(?m)^\s*-?\s*uses:\s*(\S+)(.*)$`).FindAllStringSubmatch(string(b), -1)
		if len(uses) == 0 {
			t.Errorf("%s: no actions", f)
		}
		for _, u := range uses {
			if regexp.MustCompile(`^\./\.github/workflows/[\w-]+\.yml$`).MatchString(u[1]) && u[2] == "" {
				continue
			}
			if !pinned.MatchString(u[1]) || !regexp.MustCompile(`^\s+# v\d+\.\d+\.\d+$`).MatchString(u[2]) {
				t.Errorf("%s: %s%s: want owner/repo@<40-hex sha> # vX.Y.Z", f, u[1], u[2])
			}
		}
	}
}

// The agent drives the browser sidecar, so nothing it can reach names sax: not the files the image
// copies in, nor a path, variable or policy name the Dockerfile gives it (chrome://version would
// show them, and the policy blocks chrome:// pages as it does file://).
func TestBrowserNamesNothing(t *testing.T) {
	names := regexp.MustCompile(`(?i)\bsax\b|sax[-_/]|standardax`)
	for _, f := range []string{"browser/browser.js", "browser/policy.json"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, l := range strings.Split(string(b), "\n") {
			if names.MatchString(l) {
				t.Errorf("%s:%d: %s", f, i+1, strings.TrimSpace(l))
			}
		}
	}
	b, err := os.ReadFile("browser/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	inLabel := false
	for i, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "LABEL") {
			inLabel = true // labels aren't readable from inside
		} else if !strings.HasPrefix(l, " ") {
			inLabel = false
		}
		if strings.HasPrefix(l, "#") || inLabel {
			continue
		}
		if names.MatchString(l) {
			t.Errorf("browser/Dockerfile:%d: %s", i+1, strings.TrimSpace(l))
		}
	}
	if p, _ := os.ReadFile("browser/policy.json"); !strings.Contains(string(p), `"chrome://*"`) {
		t.Error("the policy doesn't block chrome:// pages")
	}
}

// A Dockerfile that builds one of the module's commands copies every directory of the module that
// command imports (`go list -deps`), so a new import can't break the image's build unnoticed.
func TestGoBuildsCopyTheirDependencies(t *testing.T) {
	files, err := filepath.Glob("*/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	build := regexp.MustCompile(`(?m)^RUN .*\bgo build\b.*\s(\./cmd/\S+)$`)
	copyLine := regexp.MustCompile(`(?m)^COPY\s+(\S+)\s+\S+$`)
	const module = "github.com/standardax/sax"
	n := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		copied := map[string]bool{}
		for _, m := range copyLine.FindAllStringSubmatch(string(b), -1) {
			copied[strings.TrimSuffix(m[1], "/")] = true
		}
		for _, m := range build.FindAllStringSubmatch(string(b), -1) {
			n++
			out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".."+strings.TrimPrefix(m[1], ".")).Output()
			if err != nil {
				t.Fatalf("%s: go list %s: %v", f, m[1], err)
			}
			for _, p := range strings.Fields(string(out)) {
				if p != module && !strings.HasPrefix(p, module+"/") {
					continue
				}
				dir := strings.TrimPrefix(strings.TrimPrefix(p, module), "/")
				ok := dir == "" && copied["."]
				for d := dir; d != "" && !ok; d = filepath.Dir(d) {
					ok = copied[d]
					if d == "." {
						break
					}
				}
				if !ok {
					t.Errorf("%s builds %s, which imports %s, but doesn't COPY %s", f, m[1], p, dir)
				}
			}
		}
	}
	if n == 0 {
		t.Error("no Dockerfile builds a command")
	}
}

// Each npm harness installs from its committed lockfile, made for the version the Makefile builds:
// package.json, the lockfile's root and the installed package's entry all name that version, and
// the Dockerfile installs with npm-install-locked.sh, never `npm install -g`.
// The browser sidecar installs playwright-core from its lockfile, for the version the Makefile
// builds, with npm ci (never npm install).
func TestBrowserInstallsFromItsLockfile(t *testing.T) {
	ver := value(t, "Makefile", `^PLAYWRIGHT_VERSION \?= (.+)$`)
	if got := value(t, "Makefile", `^NPM_browser = (.+)$`); got != "playwright-core" {
		t.Errorf("the Makefile's package for lock-browser is %q", got)
	}
	var pj struct {
		Name         string
		Dependencies map[string]string
	}
	var lock struct {
		Packages map[string]struct {
			Version      string
			Integrity    string
			Dependencies map[string]string
		}
	}
	for f, v := range map[string]any{"browser/package.json": &pj, "browser/package-lock.json": &lock} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	if len(pj.Dependencies) != 1 || pj.Dependencies["playwright-core"] != ver || strings.Contains(pj.Name, "sax") {
		t.Errorf("browser/package.json %+v, the Makefile builds playwright-core@%s (make -C images lock-browser)", pj, ver)
	}
	if p := lock.Packages["node_modules/playwright-core"]; lock.Packages[""].Dependencies["playwright-core"] != ver || p.Version != ver || p.Integrity == "" || len(lock.Packages) != 2 {
		t.Errorf("browser/package-lock.json installs %q (integrity %q, %d packages), not playwright-core %s alone", p.Version, p.Integrity, len(lock.Packages), ver)
	}
	df, err := os.ReadFile("browser/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?m)^(RUN| &&) .*npm install`).Match(df) || !regexp.MustCompile(`(?m)^RUN npm ci `).Match(df) {
		t.Error("browser/Dockerfile doesn't install playwright-core with npm ci from its lockfile")
	}
}

func TestNpmHarnessesInstallFromLockfiles(t *testing.T) {
	for img, pkg := range map[string]string{
		"claude-code": "@anthropic-ai/claude-code",
		"codex":       "@openai/codex",
		"opencode":    "opencode-ai",
		"pi":          "@earendil-works/pi-coding-agent",
	} {
		if got := value(t, "Makefile", `^NPM_`+img+` = (.+)$`); got != pkg {
			t.Errorf("%s: the Makefile's package %q", img, got)
		}
		verVar := strings.ToUpper(strings.ReplaceAll(img, "-", "_")) + "_VERSION"
		ver := value(t, "Makefile", `^`+verVar+` \?= (.+)$`)
		var pj struct{ Dependencies map[string]string }
		var lock struct {
			Packages map[string]struct {
				Version      string
				Integrity    string
				Dependencies map[string]string
			}
		}
		for f, v := range map[string]any{img + "/package.json": &pj, img + "/package-lock.json": &lock} {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, v); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
		}
		if len(pj.Dependencies) != 1 || pj.Dependencies[pkg] != ver {
			t.Errorf("%s: package.json %v, the Makefile builds %s@%s (make -C images lock-%s)", img, pj.Dependencies, pkg, ver, img)
		}
		if root, p := lock.Packages[""], lock.Packages["node_modules/"+pkg]; root.Dependencies[pkg] != ver || p.Version != ver || p.Integrity == "" {
			t.Errorf("%s: the lockfile is for %q, installs %q (integrity %q), not %s", img, root.Dependencies[pkg], p.Version, p.Integrity, ver)
		}
		df, err := os.ReadFile(img + "/Dockerfile")
		if err != nil {
			t.Fatal(err)
		}
		if regexp.MustCompile(`(?m)^(RUN| &&) .*npm install -g`).Match(df) || !strings.Contains(string(df), `npm-install-locked.sh /tmp/npm-lock "`+pkg+`" "${`+verVar+`}"`) {
			t.Errorf("%s/Dockerfile doesn't install %s from its lockfile", img, pkg)
		}
		if arg := value(t, img+"/Dockerfile", `^ARG `+verVar+`=(.+)$`); arg != ver {
			t.Errorf("%s/Dockerfile: ARG %s=%s, the Makefile builds %s", img, verVar, arg, ver)
		}
	}
}

var update = flag.Bool("update", false, "rewrite inputs.sum for images whose tags moved")

// builtImages are the images `make -C images` builds (its all target).
func builtImages(t *testing.T) []string {
	return strings.Fields(value(t, "Makefile", `^all: (.+)$`))
}

// makeCmd is make with args, in an environment without the Makefile's variables (or make's own):
// an IMAGE_REV or BUILD a developer exported would otherwise change the tags and recipes hashed.
func makeCmd(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	b, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	drop := map[string]bool{"MAKEFLAGS": true, "MAKEOVERRIDES": true, "MFLAGS": true, "MAKELEVEL": true}
	for _, m := range regexp.MustCompile(`(?m)^(?:export\s+|override\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*[?:+!]?=`).FindAllStringSubmatch(string(b), -1) {
		drop[m[1]] = true
	}
	cmd := exec.Command("make", args...)
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !drop[k] {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	return cmd
}

// imageInputs is an image's tag and a hash of everything its build takes: the files of its build
// directory (and common/ for the images built with it, the module's source a Go-building Dockerfile
// copies, test files aside) and its build command as make runs it, the build arguments' values
// included (`make -n`, with agy's platform fixed and white space normalized).
func imageInputs(t *testing.T, img string) (tag, sum string) {
	t.Helper()
	out, err := makeCmd(t, "-s", "tag-"+img).Output()
	if err != nil {
		t.Fatalf("make tag-%s: %v", img, err)
	}
	tag = strings.TrimSpace(string(out))
	recipe, err := makeCmd(t, "-n", img, "AGY_ARCH=amd64").Output()
	if err != nil {
		t.Fatalf("make -n %s: %v", img, err)
	}
	dir := img
	if img == "proxy-base" {
		dir = "proxy"
	}
	roots := []string{dir}
	// The contexts a build reads: its directory, common/ (--build-context), or the module's root
	// for a Go image. Another context would be an input this hash doesn't see: refuse it.
	for _, m := range regexp.MustCompile(`--build-context\s+(\S+)`).FindAllStringSubmatch(string(recipe), -1) {
		if m[1] != "common=common" {
			t.Fatalf("%s: a build context imageInputs doesn't hash: %s", img, m[1])
		}
		roots = append(roots, "common")
	}
	if f := strings.Fields(string(recipe)); len(f) == 0 || (f[len(f)-1] != dir && f[len(f)-1] != "..") {
		t.Fatalf("%s: built from a context imageInputs doesn't hash: %q", img, f)
	}
	df, err := os.ReadFile(filepath.Join(dir, "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?m)^RUN .*\bgo build\b`).Match(df) {
		// Built from the module's root (the build context is ..): what it copies from there.
		for _, m := range regexp.MustCompile(`(?m)^COPY\s+([^-\s]\S*)\s+\S+$`).FindAllStringSubmatch(string(df), -1) {
			roots = append(roots, filepath.Join("..", m[1]))
		}
	}
	// make versions print a recipe's continued lines with different indentation.
	h := sha256.New()
	fmt.Fprintf(h, "recipe\x00%s\n", strings.Join(strings.Fields(strings.ReplaceAll(string(recipe), "\\\n", " ")), " "))
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(p, "_test.go") || strings.Contains(p, "/testdata/") {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "%s\x00%x\n", filepath.ToSlash(p), sha256.Sum256(b))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return tag, fmt.Sprintf("%x", h.Sum(nil))
}

// An image's tag moves whenever what it's built from does (its Dockerfile, the files it copies,
// common/, a lockfile, a pinned version or build argument): a rebuild never takes a tag an older
// build has (docs/internals/sandbox.md, "Images"). inputs.sum holds each image's tag and inputs'
// hash; after a tag moves, `go test ./images -run TestImageInputsMoveTheTag -update` rewrites it
// (after a change to the hashing itself, empty the file first).
// What imageInputs hashes doesn't depend on the developer's environment: an exported Makefile
// variable doesn't move it.
func TestImageInputsIgnoreTheEnvironment(t *testing.T) {
	img := builtImages(t)[0]
	tag, sum := imageInputs(t, img)
	t.Setenv("IMAGE_REV", "r999")
	t.Setenv("BUILD", "podman build")
	t.Setenv("PREFIX", "elsewhere/")
	if tag2, sum2 := imageInputs(t, img); tag2 != tag || sum2 != sum {
		t.Errorf("%s: with the Makefile's variables exported: %s %s, want %s %s", img, tag2, sum2, tag, sum)
	}
}

func TestImageInputsMoveTheTag(t *testing.T) {
	type entry struct{ tag, sum string }
	committed := map[string]entry{}
	if b, err := os.ReadFile("inputs.sum"); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if f := strings.Fields(l); len(f) == 3 {
				committed[f[0]] = entry{f[1], f[2]}
			}
		}
	} else if !*update {
		t.Fatal(err)
	}
	var lines []string
	stale := false
	for _, img := range builtImages(t) {
		tag, sum := imageInputs(t, img)
		lines = append(lines, img+" "+tag+" "+sum)
		was, ok := committed[img]
		switch {
		case ok && was.tag == tag && was.sum != sum:
			t.Errorf("%s: what it's built from changed but its tag (%s) didn't: bump IMAGE_REV for the harness images, or the image's own tag variable in the Makefile (and the runner's default), then run with -update", img, tag)
		case !ok || was != (entry{tag, sum}):
			stale = true
		}
	}
	if stale && !t.Failed() {
		if !*update {
			t.Error("inputs.sum is out of date (a tag moved): go test ./images -run TestImageInputsMoveTheTag -update")
		} else if err := os.WriteFile("inputs.sum", []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// `make push` never sends an image outside PUBLISH_IMAGES to sax's own registry (the Makefile's default),
// so a maintainer's push by hand can't publish a proprietary agent CLI; to another registry it goes.
func TestPushKeepsUnpublishedImagesOffSaxRegistry(t *testing.T) {
	for _, c := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"-n", "push-claude-code"}, false},
		{[]string{"-n", "push-cursor", "REGISTRY=ghcr.io/standardax/"}, false},
		{[]string{"-n", "push"}, false},
		{[]string{"-n", "push-claude-code", "REGISTRY=ghcr.io/example"}, true},
		{[]string{"-n", "push-codex"}, true},
	} {
		out, err := makeCmd(t, c.args...).CombinedOutput()
		if (err == nil) != c.ok {
			t.Errorf("make %q: err %v, want ok=%v:\n%s", c.args, err, c.ok, out)
		}
		if !c.ok && !strings.Contains(string(out), "isn't published to ghcr.io/standardax") {
			t.Errorf("make %q: no refusal:\n%s", c.args, out)
		}
	}
}
