//go:build docker

// go test -tags docker -p 1 -run TestCandidatePackageInstalledDocker ./internal/runner (needs the
// agent image and the proxy base image, make -C images)

package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A fix candidate's npm tarball is installed in the agent's folder before the first turn, and
// its skill is in ~/.claude/skills, as the agent finds them.
func TestCandidatePackageInstalledDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:3"} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	dir := t.TempDir()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	pj := []byte(`{"name":"probe-pkg","version":"9.9.9","main":"index.js"}`)
	idx := []byte("module.exports = 1;\n")
	for _, f := range []struct {
		name string
		b    []byte
	}{{"package/package.json", pj}, {"package/index.js", idx}} {
		tw.WriteHeader(&tar.Header{Name: f.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(f.b))})
		tw.Write(f.b)
	}
	tw.Close()
	zw.Close()
	tgz := filepath.Join(dir, "probe-pkg-9.9.9.tgz")
	os.WriteFile(tgz, buf.Bytes(), 0o644)
	skill := filepath.Join(dir, "probe-skill")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: probe-skill\ndescription: x\n---\nx\n"), 0o644)

	spec := testSpec(t, "x/pkg")
	spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/pkgref"
	spec.Replay = &Replay{Packages: []Package{{Manager: "npm", Name: "probe-pkg", File: tgz}}, Skills: []Skill{{Name: "probe-skill", Dir: skill}}}
	hooks := Hooks{Drive: startOnly, Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run { return passIfReplies(ctx, r, j) }}
	// fix's live runs install the released version the same way, said as the live side's.
	live := testSpec(t, "x/pkg-live")
	live.Image, live.Reference, live.ReferenceDir = image, true, "testdata/pkgref"
	live.Replay = &Replay{Packages: []Package{{Manager: "npm", Name: "probe-pkg", File: tgz, Live: true}}, Skills: []Skill{{Name: "probe-skill", Dir: skill}}}
	lres, err := Run(context.Background(), live, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(lres.Verdict.Notes, "\n"); lres.Record.Incomplete != "" || len(lres.Record.Turns) != 1 || lres.Record.Turns[0].Reply != "9.9.9 probe-skill" ||
		!strings.Contains(notes, "live package (the released version): npm:probe-pkg@probe-pkg-9.9.9.tgz installed before the first turn") || strings.Contains(notes, "candidate package") {
		t.Errorf("the live side's install: %q %+v\n%s", lres.Record.Incomplete, lres.Record.Turns, notes)
	}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Incomplete != "" {
		t.Fatal(r.Incomplete)
	}
	if len(r.Turns) != 1 || r.Turns[0].Reply != "9.9.9 probe-skill" {
		t.Fatalf("the agent's world: %+v", r.Turns)
	}
	// The package's node_modules is in the agent's world, never in the snapshots (snapshot.go).
	om := strings.Join(r.Omitted, ",")
	if !strings.Contains(om, "start/node_modules") || !strings.Contains(om, "snap/work/node_modules") {
		t.Errorf("omitted %q", om)
	}
	for _, d := range []string{"start/node_modules", "snap/work/node_modules"} {
		if _, err := os.Stat(filepath.Join(spec.RunDir, d)); err == nil {
			t.Errorf("%s was kept", d)
		}
	}
}

// A candidate's pip wheel replaces the release Prepare installed even at the same version (a
// patched wheel before its version is bumped); a plain pip install would keep the release.
func TestPipArchiveReplacesSameVersionDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("image %s isn't built (make -C images)", image)
	}
	const wheel = "/tmp/b/probesdk-1.2.0-py3-none-any.whl"
	argvs, err := Package{Manager: "pip", Name: "probesdk", File: "/host/x.whl"}.installArgvs(wheel)
	if err != nil {
		t.Fatal(err)
	}
	var cmds []string
	for _, a := range argvs {
		cmds = append(cmds, strings.Join(a, " "))
	}
	// Two wheels of probesdk 1.2.0: the release (a) and the patched one (b).
	script := `set -e
python3 - <<'PY'
import zipfile, os
for d, v in (("a", "release"), ("b", "patched")):
    os.makedirs("/tmp/" + d, exist_ok=True)
    with zipfile.ZipFile("/tmp/%s/probesdk-1.2.0-py3-none-any.whl" % d, "w") as z:
        z.writestr("probesdk.py", "V = %r\n" % v)
        z.writestr("probesdk-1.2.0.dist-info/METADATA", "Metadata-Version: 2.1\nName: probesdk\nVersion: 1.2.0\n")
        z.writestr("probesdk-1.2.0.dist-info/WHEEL", "Wheel-Version: 1.0\nGenerator: test\nRoot-Is-Purelib: true\nTag: py3-none-any\n")
        z.writestr("probesdk-1.2.0.dist-info/RECORD", "")
PY
python3 -m pip install -q --disable-pip-version-check --no-input /tmp/a/probesdk-1.2.0-py3-none-any.whl
`
	plain := script + "python3 -m pip install -q --disable-pip-version-check --no-input " + wheel + "\npython3 -c 'import probesdk; print(probesdk.V)'\n"
	fixed := script + strings.Join(cmds, "\n") + "\npython3 -c 'import probesdk; print(probesdk.V)'\n"
	for want, s := range map[string]string{"release": plain, "patched": fixed} {
		out, err := exec.Command("docker", "run", "--rm", "--network", "none", "--user", "agent", image, "sh", "-c", s).CombinedOutput()
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if err != nil || lines[len(lines)-1] != want {
			t.Errorf("want %s: %v\n%s", want, err, out)
		}
	}
}
