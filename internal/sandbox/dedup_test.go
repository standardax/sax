package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// A NewCapBuffer keeps its limit: a write that fills it exactly isn't a cut; the first byte past
// it is, and runs full once.
func TestCapBufferLimit(t *testing.T) {
	calls := 0
	c := NewCapBuffer(4, func() { calls++ })
	c.Write([]byte("ab"))
	c.Write([]byte("cd"))
	c.Write(nil)
	if string(c.Bytes()) != "abcd" || c.Truncated() || calls != 0 {
		t.Fatalf("exact fill: %q %v %d", c.Bytes(), c.Truncated(), calls)
	}
	if n, err := c.Write([]byte("ef")); n != 2 || err != nil {
		t.Fatalf("over: %d %v", n, err)
	}
	c.Write([]byte("g"))
	if string(c.Bytes()) != "abcd" || !c.Truncated() || calls != 1 {
		t.Fatalf("past it: %q %v %d", c.Bytes(), c.Truncated(), calls)
	}
	n := NewCapBuffer(2, nil)
	n.Write([]byte("xyz"))
	if string(n.Bytes()) != "xy" || !n.Truncated() {
		t.Fatalf("no full: %q %v", n.Bytes(), n.Truncated())
	}
}

// What's copied in: the workspace and the home, the agent's, then each mount in order, root's
// when read-only.
func TestStage(t *testing.T) {
	mounts := []Mount{{Host: "/h/a", Container: "/a", ReadOnly: true}, {Host: "/h/b", Container: "/b"}}
	got := Stage("/h/work", "/h/home", mounts)
	want := []Staged{{"/h/work", AgentWork, OwnedByAgent}, {"/h/home", AgentHome, OwnedByAgent},
		{"/h/a", "/a", OwnedByRoot}, {"/h/b", "/b", OwnedByAgent}}
	if !reflect.DeepEqual(got, want) || AgentWork != "/work" || AgentHome != "/home/agent" {
		t.Fatalf("%+v", got)
	}
	if got := Stage("w", "h", nil); len(got) != 2 {
		t.Fatalf("no mounts: %+v", got)
	}
}

// Each exec's docker command line: the agent's as agent in /work, root's as root in / with the
// system's environment (as a file), a sidecar's as the image's user in the image's folder unless
// asked; -i with any stdin; an empty argv refused before docker runs.
func TestDockerExecArgv(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	scriptDocker(t, `echo "$*" >> `+log)
	ctx := context.Background()
	s := &Sandbox{agent: "dev-1"}
	d := &dockerSidecars{containers: map[string]string{"db": "dev-1-sc-db"}}
	s.Exec(ctx, []string{"ls"}, ExecOptions{})
	s.Exec(ctx, []string{"ls"}, ExecOptions{Dir: "/work/app", Stdin: []byte("x")})
	s.ExecRoot(ctx, []string{"id"}, ExecOptions{Env: map[string]string{"PATH": "/evil"}})
	d.Exec(ctx, "db", []string{"pg_isready"}, ExecOptions{})
	d.Exec(ctx, "db", []string{"psql"}, ExecOptions{Dir: "/tmp", StdinStream: strings.NewReader("")})
	b, _ := os.ReadFile(log)
	want := []string{
		"exec -u agent -w /work dev-1 ls",
		"exec -u agent -w /work/app -i dev-1 ls",
		"exec -u root -w / --env-file /dev/fd/3 dev-1 id",
		"exec dev-1-sc-db pg_isready",
		"exec -w /tmp -i dev-1-sc-db psql",
	}
	if got := strings.Split(strings.TrimSpace(string(b)), "\n"); !reflect.DeepEqual(got, want) {
		t.Errorf("argv:\n%s", strings.Join(got, "\n"))
	}
	for _, err := range []error{
		func() error { _, err := s.Exec(ctx, nil, ExecOptions{}); return err }(),
		func() error { _, err := s.ExecRoot(ctx, nil, ExecOptions{}); return err }(),
		func() error { _, err := d.Exec(ctx, "db", nil, ExecOptions{}); return err }(),
	} {
		if err == nil || err.Error() != "sandbox: empty argv" {
			t.Errorf("empty argv: %v", err)
		}
	}
	if _, err := d.Exec(ctx, "nope", nil, ExecOptions{}); err == nil || !strings.Contains(err.Error(), `no sidecar "nope"`) {
		t.Errorf("unknown sidecar first: %v", err)
	}
}

// BuildLinuxFor gives a build it made again while its binary is there, builds again once it's
// gone, and keeps no failed build.
func TestBuildLinuxForCache(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.WriteFile(bin, []byte("x"), 0o755)
	key := dir + "|amd64|tool"
	proxyBuilds.mu.Lock()
	if proxyBuilds.bins == nil {
		proxyBuilds.bins = map[string]string{}
	}
	proxyBuilds.bins[key] = bin
	proxyBuilds.mu.Unlock()
	t.Cleanup(func() { proxyBuilds.mu.Lock(); delete(proxyBuilds.bins, key); proxyBuilds.mu.Unlock() })
	if got, err := BuildLinuxFor(context.Background(), dir, "amd64", "tool"); got != bin || err != nil {
		t.Fatalf("cached: %q %v", got, err)
	}
	os.Remove(bin)
	// dir holds no module: the build again fails, and isn't kept.
	if _, err := BuildLinuxFor(context.Background(), dir, "amd64", "tool"); err == nil {
		t.Fatal("a gone binary was given again")
	}
	proxyBuilds.mu.Lock()
	kept := proxyBuilds.bins[key]
	proxyBuilds.mu.Unlock()
	if kept != bin {
		t.Errorf("the failed build replaced the entry: %q", kept)
	}
	if _, err := BuildLinuxFor(context.Background(), dir, "arm64", "tool"); err == nil {
		t.Fatal("built from nothing")
	}
	proxyBuilds.mu.Lock()
	_, ok := proxyBuilds.bins[dir+"|arm64|tool"]
	proxyBuilds.mu.Unlock()
	if ok {
		t.Error("a failed build was kept")
	}
}

// A group's sidecars start side by side and are removed in their order, then the network; one
// that fails is removed at once and its siblings when the start fails; a network that can't be
// made removes no sidecar.
func TestStartSidecarsGroup(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	f := filepath.Join(t.TempDir(), "f")
	os.WriteFile(f, []byte("x"), 0o600)
	start := func(script string, cs ...Sidecar) (Sidecars, error, []string) {
		os.Remove(log)
		scriptDocker(t, `echo "$*" >> `+log+"\n"+`[ "$1 $2" = "network inspect" ] && echo '{"internal":true,"ipam":[{"Subnet":"172.20.0.0/16"}]}' && exit 0`+"\n"+script)
		g, err := Docker{}.StartSidecars(context.Background(), SidecarSpec{Sidecars: cs})
		b, _ := os.ReadFile(log)
		return g, err, strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	has := func(lines []string, pre string) int {
		n := 0
		for _, l := range lines {
			if strings.HasPrefix(l, pre) {
				n++
			}
		}
		return n
	}
	a, b := Sidecar{Name: "a", Image: "img"}, Sidecar{Name: "b", Image: "img"}
	g, err, _ := start(`case "$1" in info) echo 4 ;; esac`, a, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Exec(context.Background(), "b", []string{"true"}, ExecOptions{}); err != nil {
		t.Fatal(err)
	}
	os.Remove(log)
	if err := g.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	stop, _ := os.ReadFile(log)
	if lines := strings.Split(strings.TrimSpace(string(stop)), "\n"); len(lines) != 3 || !strings.HasSuffix(lines[0], "-sc-a") ||
		!strings.HasSuffix(lines[1], "-sc-b") || !strings.HasPrefix(lines[2], "network rm") {
		t.Errorf("stop: %q", lines)
	}

	// b's file copy fails: b is removed at once, a and the network when the start fails; the
	// second removal of b is a container docker no longer has.
	bf := Sidecar{Name: "b", Image: "img", Files: []SidecarFile{{Host: f, Path: "/x", Mode: 0o600}}}
	_, err, lines := start(`case "$1" in info) echo 4 ;; cp) cat >/dev/null; echo "no space" >&2; exit 1 ;;
rm) case "$*" in *-sc-b*) [ -f `+log+`.gone ] && { echo "Error: No such container" >&2; exit 1; }; touch `+log+`.gone ;; esac ;; esac`, a, bf)
	if err == nil || strings.Contains(err.Error(), "cleanup failed") {
		t.Fatalf("partial: %v", err)
	}
	if has(lines, "start ") > 1 || slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "start ") && strings.HasSuffix(l, "-sc-b") }) ||
		has(lines, "rm -f -v ") != 3 || has(lines, "network rm") != 1 {
		t.Errorf("partial: %q", lines)
	}

	_, err, lines = start(`case "$1" in network) [ "$2" = create ] && exit 1 ;; esac`, a, b)
	if err == nil || has(lines, "rm -f -v ") != 0 || has(lines, "run ") != 0 || has(lines, "create ") != 0 {
		t.Errorf("no network: %v %q", err, lines)
	}
}
