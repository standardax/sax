package sandbox

import (
	"archive/tar"
	"context"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A sidecar's User and Files are checked before anything starts: a numeric user, files at clean
// absolute paths, once each, with permission bits only (no setuid, setgid or sticky bit).
func TestCheckSidecarUserAndFiles(t *testing.T) {
	f := SidecarFile{Host: "/bin/sh", Path: "/usr/local/libexec/mcp-host", Mode: 0o700}
	ok := []Sidecar{
		{Name: "mcp-notes", Image: "x", User: "0", Files: []SidecarFile{f}},
		{Name: "mcp-notes", Image: "x", User: "1000:1000"},
	}
	for _, c := range ok {
		if err := CheckSidecars([]Sidecar{c}); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	with := func(mod func(*SidecarFile)) []SidecarFile {
		g := f
		mod(&g)
		return []SidecarFile{g}
	}
	for name, c := range map[string]Sidecar{
		"a user name":       {User: "root"},
		"a flag as user":    {User: "-0"},
		"user and group":    {User: "0:"},
		"relative path":     {Files: with(func(g *SidecarFile) { g.Path = "usr/bin/x" })},
		"unclean path":      {Files: with(func(g *SidecarFile) { g.Path = "/usr/../etc/x" })},
		"the root":          {Files: with(func(g *SidecarFile) { g.Path = "/" })},
		"setuid":            {Files: with(func(g *SidecarFile) { g.Mode = 0o4755 })},
		"a directory mode":  {Files: with(func(g *SidecarFile) { g.Mode = os.ModeDir | 0o755 })},
		"a relative host":   {Files: with(func(g *SidecarFile) { g.Host = "bin/sh" })},
		"a negative owner":  {Files: with(func(g *SidecarFile) { g.UID = -1 })},
		"the same path two": {Files: []SidecarFile{f, f}},
	} {
		c.Name, c.Image = "mcp-notes", "x"
		if err := CheckSidecars([]Sidecar{c}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A sidecar with Files is created, filled with docker cp (each file at its path, with its mode and
// owner, before anything in it runs) and only then started; User is its --user. One without
// Files is run in one step, as before.
func TestDockerSidecarFilesAndUser(t *testing.T) {
	dir := t.TempDir()
	log, tarPath := filepath.Join(dir, "log"), filepath.Join(dir, "cp.tar")
	scriptDocker(t, `echo "$*" >> `+log+`
case "$1" in cp) cat > `+tarPath+` ;; info) echo 4 ;; esac`)
	bin := filepath.Join(dir, "mcp-host")
	if err := os.WriteFile(bin, []byte("#!/bin/true\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &dockerSidecars{id: "abc", internal: "dev-abc-int", containers: map[string]string{}}
	c := Sidecar{Name: "mcp-notes", Image: "img:1", User: "0", Args: []string{"/usr/local/libexec/mcp-host", "serve"},
		CapAdd: SidecarCaps, Files: []SidecarFile{{Host: bin, Path: "/usr/local/libexec/mcp-host", Mode: 0o700}}}
	if err := d.run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	var steps []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if !strings.HasPrefix(l, "info") {
			steps = append(steps, l)
		}
	}
	if len(steps) != 3 || !strings.HasPrefix(steps[0], "create --name dev-abc-sc-mcp-notes") ||
		steps[1] != "cp - dev-abc-sc-mcp-notes:/" || steps[2] != "start dev-abc-sc-mcp-notes" {
		t.Fatalf("steps:\n%s", strings.Join(steps, "\n"))
	}
	if !strings.Contains(steps[0], " --user 0 ") || !strings.Contains(steps[0], " --cap-drop ALL ") ||
		!strings.Contains(steps[0], "no-new-privileges") || !strings.HasSuffix(steps[0], "img:1 /usr/local/libexec/mcp-host serve") {
		t.Errorf("create: %s", steps[0])
	}
	tf, err := os.Open(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer tf.Close()
	tr := tar.NewReader(tf)
	h, err := tr.Next()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(tr)
	if h.Name != "usr/local/libexec/mcp-host" || h.Typeflag != tar.TypeReg || h.Mode != 0o700 || h.Uid != 0 || h.Gid != 0 || string(body) != "#!/bin/true\n" {
		t.Errorf("entry %+v %q", h, body)
	}
	if _, err := tr.Next(); err != io.EOF {
		t.Errorf("more than the one file: %v", err)
	}

	// Without Files: one docker run, the user as given.
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := d.run(context.Background(), Sidecar{Name: "db", Image: "postgres:17", User: "999:999"}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(log)
	if !strings.Contains(string(b), "run -d --name dev-abc-sc-db") || !strings.Contains(string(b), "--user 999:999") || strings.Contains(string(b), "\ncp ") {
		t.Errorf("run: %s", b)
	}
}

// A file that isn't a regular file on the host is refused before the sidecar is created, and a
// failed copy removes the container.
func TestDockerSidecarFilesRefused(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	scriptDocker(t, `echo "$*" >> `+log+`
case "$1" in cp) cat >/dev/null; echo "no space" >&2; exit 1 ;; info) echo 4 ;; esac`)
	d := &dockerSidecars{id: "abc", internal: "dev-abc-int", containers: map[string]string{}}
	if err := d.run(context.Background(), Sidecar{Name: "x", Image: "i", Files: []SidecarFile{{Host: dir, Path: "/x", Mode: 0o700}}}); err == nil {
		t.Error("a directory was copied as a file")
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "create") {
		t.Errorf("created before the files were checked: %s", b)
	}
	f := filepath.Join(dir, "f")
	os.WriteFile(f, []byte("x"), 0o600)
	if err := d.run(context.Background(), Sidecar{Name: "x", Image: "i", Files: []SidecarFile{{Host: f, Path: "/x", Mode: 0o700}}}); err == nil {
		t.Fatal("a failed copy started the sidecar")
	}
	b, _ := os.ReadFile(log)
	if strings.Contains(string(b), "start ") || !strings.Contains(string(b), "rm -f -v dev-abc-sc-x") {
		t.Errorf("after a failed copy: %s", b)
	}
	if _, err := d.container("x"); err == nil {
		t.Error("a sidecar that didn't start is still recorded")
	}
}

// A backend without IsolatedSidecars refuses a sidecar with Files or a User: it can't promise the
// agent never sees them.
func TestStartSidecarsNeedsIsolation(t *testing.T) {
	b := sidecarsOnly{}
	for _, c := range []Sidecar{{Name: "m", Image: "x", User: "0"}, {Name: "m", Image: "x", Files: []SidecarFile{{Host: "/bin/sh", Path: "/x", Mode: 0o700}}}} {
		_, err := StartSidecars(context.Background(), b, SidecarSpec{Sidecars: []Sidecar{c}})
		if err == nil || !strings.Contains(err.Error(), "isolated sidecars") {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if !Docker.Capabilities(Docker{}).IsolatedSidecars {
		t.Error("Docker doesn't claim isolated sidecars")
	}
	if m := (Capabilities{Sidecars: true}).Missing(Capabilities{IsolatedSidecars: true}); strings.Join(m, ",") != "isolated sidecars" {
		t.Errorf("missing %q", m)
	}
}

type sidecarsOnly struct{ Docker }

func (sidecarsOnly) Name() string { return "partial" }
func (sidecarsOnly) Capabilities() Capabilities {
	return Capabilities{StrictEgress: true, Sidecars: true}
}

// Docker's sandbox reports the agent's address on the run's private network (AgentAddresser).
func TestDockerAgentAddr(t *testing.T) {
	scriptDocker(t, `echo '{"dev-abc-int":{"IPAddress":"172.18.0.5"},"dev-abc-ext":{"IPAddress":"172.19.0.2"}}'`)
	sb := &Sandbox{agent: "dev-abc-agent", internal: "dev-abc-int"}
	var in Instance = sb
	aa, ok := in.(AgentAddresser)
	if !ok {
		t.Fatal("not an AgentAddresser")
	}
	a, err := aa.AgentAddr(context.Background())
	if err != nil || a != netip.MustParseAddr("172.18.0.5") {
		t.Fatalf("%v %v", a, err)
	}
	if !Docker.Capabilities(Docker{}).AgentAddr {
		t.Error("Docker doesn't claim AgentAddr")
	}
	if err := CheckInstance(Capabilities{AgentAddr: true}, bareInstance{}); err == nil || !strings.Contains(err.Error(), "AgentAddresser") {
		t.Errorf("a claim not kept: %v", err)
	}
	if !Implemented(sb, nil).AgentAddr {
		t.Error("Implemented misses AgentAddresser")
	}
}
