package sandbox

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const fakeDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// SAX_DOCKER_RUNTIME takes only a runtime's name, and only one the daemon lists: never a silent
// fallback to the daemon's default.
func TestRuntimeArgs(t *testing.T) {
	fakeDocker(t)
	ctx := context.Background()
	t.Setenv(RuntimeEnv, "")
	if a, err := RuntimeArgs(ctx); err != nil || a != nil {
		t.Errorf("unset: %q %v, want none", a, err)
	}
	t.Setenv(RuntimeEnv, "runsc")
	if a, err := RuntimeArgs(ctx); err != nil || strings.Join(a, " ") != "--runtime runsc" {
		t.Errorf("runsc: %q %v", a, err)
	}
	t.Setenv(RuntimeEnv, "kata")
	if _, err := RuntimeArgs(ctx); err == nil || !strings.Contains(err.Error(), "no runtime \"kata\" (it has runc, runsc)") {
		t.Errorf("a runtime the daemon lacks: %v", err)
	}
	for _, bad := range []string{"-x", "run sc", "runsc;rm", "../runsc"} {
		t.Setenv(RuntimeEnv, bad)
		if _, err := RuntimeArgs(ctx); err == nil {
			t.Errorf("%q taken as a runtime name", bad)
		}
	}
}

// Every container Start makes carries --runtime, and each is read back before it runs anything:
// one the daemon put under another runtime fails Start, which removes what it made.
func TestStartEnforcesTheRuntime(t *testing.T) {
	newSpec := func(t *testing.T) Spec {
		root := t.TempDir()
		bin := filepath.Join(root, "sax-proxy")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, d := range []string{"run", "work", "home"} {
			if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return Spec{RunDir: filepath.Join(root, "run"), Image: "img", Workspace: filepath.Join(root, "work"), Home: filepath.Join(root, "home"),
			ProxyBinary: bin, ProxyConfig: []byte(`{"out_dir":"` + ProxyOutDir + `"}`)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	t.Run("passed and checked", func(t *testing.T) {
		log := fakeDocker(t)
		t.Setenv(RuntimeEnv, "runsc")
		t.Setenv(DNSEnv, "1.1.1.1")
		sb, err := Start(ctx, newSpec(t))
		if err != nil {
			t.Fatal(err)
		}
		if sb.Runtime() != "runsc" {
			t.Errorf("Runtime() = %q", sb.Runtime())
		}
		if _, err := RunOffline(ctx, OfflineSpec{Image: "img", Workspace: t.TempDir(), Home: t.TempDir(), Argv: []string{"true"}}); err != nil {
			t.Fatal(err)
		}
		if err := sb.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		calls := readCalls(t, log)
		made := 0
		for _, c := range strings.Split(calls, "\n") {
			if strings.HasPrefix(c, "create ") || strings.HasPrefix(c, "run ") {
				made++
				if !strings.Contains(c, " --runtime runsc ") {
					t.Errorf("a container without --runtime runsc: %s", c)
				}
			}
		}
		if made < 3 {
			t.Errorf("only %d containers made:\n%s", made, calls)
		}
		if n := strings.Count(calls, "{{.HostConfig.Runtime}}"); n < 3 {
			t.Errorf("the runtime was read back %d times, want one per container:\n%s", n, calls)
		}
	})
	// The fake answers each container's runtime as its create gave it, but for one: the agent's,
	// then the proxy's. Neither starts.
	for _, which := range []string{"-agent", "-proxy"} {
		t.Run("another runtime is refused"+which, func(t *testing.T) {
			log := fakeDocker(t)
			t.Setenv(RuntimeEnv, "runsc")
			t.Setenv(DNSEnv, "1.1.1.1")
			t.Setenv("FAKE_WRONG_RUNTIME", which)
			if _, err := Start(ctx, newSpec(t)); err == nil || !strings.Contains(err.Error(), `runs under runtime "wrong", not SAX_DOCKER_RUNTIME=runsc`) {
				t.Fatalf("Start: %v", err)
			}
			calls := readCalls(t, log)
			for _, c := range strings.Split(calls, "\n") {
				if (strings.HasPrefix(c, "start ") || strings.HasPrefix(c, "exec ")) && strings.Contains(c, which) {
					t.Errorf("the container ran something before its runtime was refused: %s", c)
				}
				if strings.HasPrefix(c, "run ") {
					t.Errorf("a container ran without being read back first: %s", c)
				}
			}
			if !strings.Contains(calls, "rm -f") {
				t.Errorf("Start didn't remove what it made:\n%s", calls)
			}
		})
	}
	t.Run("unset passes nothing and records the default", func(t *testing.T) {
		log := fakeDocker(t)
		t.Setenv(RuntimeEnv, "")
		sb, err := Start(ctx, newSpec(t))
		if err != nil {
			t.Fatal(err)
		}
		defer sb.Stop(ctx)
		if sb.Runtime() != "runc" {
			t.Errorf("Runtime() = %q, want the daemon's default", sb.Runtime())
		}
		if calls := readCalls(t, log); strings.Contains(calls, "--runtime") {
			t.Errorf("--runtime passed with %s unset:\n%s", RuntimeEnv, calls)
		}
	})
}

// SAX_PROXY_IMAGE must be pinned by digest. A missing one is pulled with nothing of the run's in
// the docker CLI's environment (a credential helper inherits it), and the proxy's container,
// whose CLI environment holds every real value, is created with --pull never.
func TestProxyImage(t *testing.T) {
	pinned := "registry.example/sax/proxy-base:3@" + fakeDigest
	t.Setenv(ProxyImageEnv, "")
	if img, p, err := proxyImage(""); err != nil || img != DefaultProxyImage || p {
		t.Errorf("default: %q %v %v", img, p, err)
	}
	if img, _, err := proxyImage("spec/img:1"); err != nil || img != "spec/img:1" {
		t.Errorf("the spec's: %q %v", img, err)
	}
	t.Setenv(ProxyImageEnv, pinned)
	if img, p, err := proxyImage(""); err != nil || img != pinned || !p {
		t.Errorf("pinned: %q %v %v", img, p, err)
	}
	if img, _, _ := proxyImage("spec/img:1"); img != "spec/img:1" {
		t.Errorf("the spec's doesn't win: %q", img)
	}
	for _, bad := range []string{"sax/proxy-base:3", "@" + fakeDigest, "-x@" + fakeDigest, "a b@" + fakeDigest, "x@sha256:abc", "x@sha256:" + strings.ToUpper(fakeDigest[7:]), "x/@" + fakeDigest, "x:tag:extra@" + fakeDigest} {
		t.Setenv(ProxyImageEnv, bad)
		if _, _, err := proxyImage(""); err == nil {
			t.Errorf("%q taken", bad)
		}
	}

	log := fakeDocker(t)
	t.Setenv(ProxyImageEnv, pinned)
	t.Setenv("MADE_UP_PROVIDER_API_KEY", "made-up-key-in-sax-environment")
	if err := os.WriteFile(filepath.Join(filepath.Dir(log), "no-image"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "sax-proxy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const secret = "REAL-made-up-proxy-image-0123456789"
	sb, err := Start(ctx, Spec{RunDir: filepath.Join(root, "run"), Image: "img", Workspace: t.TempDir(), Home: t.TempDir(), ProxyBinary: bin,
		ProxyConfig: []byte(`{"out_dir":"` + ProxyOutDir + `","credentials":[{"parts":{"k":{"real":"` + secret + `"}}}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(ctx)
	calls := readCalls(t, log)
	if !strings.Contains(calls, "pull --quiet "+pinned+"\n") {
		t.Errorf("the missing image wasn't pulled:\n%s", calls)
	}
	env, err := os.ReadFile(filepath.Join(filepath.Dir(log), "pull-env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{secret, "SAX_PROXY_CONFIG", "made-up-key-in-sax-environment"} {
		if strings.Contains(string(env), bad) {
			t.Errorf("docker pull ran with %q in its environment", bad)
		}
	}
	creates := 0
	for _, c := range strings.Split(calls, "\n") {
		if strings.HasPrefix(c, "create --name dev-") && strings.HasSuffix(c, "-config-env") {
			creates++
			// Created by digest alone: nothing looks its tag up with the proxy's environment.
			if !strings.Contains(c, " --pull never ") || !strings.Contains(c, " registry.example/sax/proxy-base@"+fakeDigest+" ") {
				t.Errorf("the proxy's create: %s", c)
			}
		}
	}
	if creates != 1 {
		t.Errorf("%d proxy creates:\n%s", creates, calls)
	}
}

func readCalls(t *testing.T, log string) string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every `docker run` and `docker create` sax builds goes through RuntimeArgs: a function that
// builds one (exec of docker with "run"/"create", or the package's docker helpers given an
// argument list starting with one) must call it.
func TestEveryContainerTakesTheRuntime(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") || fileExists(filepath.Join(p, "go.mod"))) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		bad = append(bad, containersWithoutRuntime(t, rel, src)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Errorf("functions that make a container without sandbox.RuntimeArgs:\n%s", strings.Join(bad, "\n"))
	}
	// The check itself finds one.
	for src, want := range map[string]int{
		`package x; import "os/exec"; func f() { exec.Command("docker", "run", "img").Run() }`:                                                 1,
		`package x; func f() { args := []string{"create", "--name", "x"}; docker(nil, nil, args...) }`:                                         1,
		`package x; func f() { a, _ := RuntimeArgs(nil); docker(nil, nil, append([]string{"run"}, a...)...) }`:                                 0,
		`package x; func f() { _ = []string{"run", "fix", "pick"} }`:                                                                           0,
		`package x; import "os/exec"; func f() { exec.Command("docker", append([]string{"create"}, "x")...).Run() }`:                           1,
		`package x; import "os/exec"; func f() { a, _ := sandbox.RuntimeArgs(nil); exec.Command("docker", append([]string{"run"}, a...)...) }`: 0,
	} {
		if got := containersWithoutRuntime(t, "x.go", []byte(src)); len(got) != want {
			t.Errorf("%s: %q, want %d", src, got, want)
		}
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// containersWithoutRuntime are the functions in src that build a docker run or create without
// calling RuntimeArgs.
func containersWithoutRuntime(t *testing.T, name string, src []byte) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	// Each function declared, and each function literal assigned at package level (var f = func…).
	type fn struct {
		name string
		body *ast.BlockStmt
	}
	var fns []fn
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				fns = append(fns, fn{d.Name.Name, d.Body})
			}
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				vs, ok := sp.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, v := range vs.Values {
					if fl, ok := v.(*ast.FuncLit); ok && i < len(vs.Names) {
						fns = append(fns, fn{vs.Names[i].Name, fl.Body})
					}
				}
			}
		}
	}
	var out []string
	for _, fn := range fns {
		docker, makes, runtime := false, false, false
		ast.Inspect(fn.body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				if s, err := strconv.Unquote(n.Value); err == nil && s == "docker" {
					docker = true
				}
			case *ast.Ident:
				switch n.Name {
				case "docker", "dockerCombined":
					docker = true
				case "RuntimeArgs":
					runtime = true
				}
			case *ast.CallExpr:
				for i, a := range n.Args {
					if lit(a) == "docker" && i+1 < len(n.Args) && isVerb(lit(n.Args[i+1])) {
						makes = true
					}
				}
			case *ast.CompositeLit:
				if len(n.Elts) > 0 && isVerb(lit(n.Elts[0])) {
					makes = true
				}
			}
			return true
		})
		if docker && makes && !runtime {
			out = append(out, name+": "+fn.name)
		}
	}
	return out
}

func isVerb(s string) bool { return s == "run" || s == "create" }

func lit(e ast.Expr) string {
	if b, ok := e.(*ast.BasicLit); ok && b.Kind == token.STRING {
		s, _ := strconv.Unquote(b.Value)
		return s
	}
	return ""
}

// The daemon's runtimes are asked again when DOCKER_HOST names another daemon.
func TestRuntimesPerDaemon(t *testing.T) {
	scriptDocker(t, `echo "{\"Default\":\"$FAKE_DEFAULT\",\"Runtimes\":{}}"`)
	t.Setenv(RuntimeEnv, "")
	t.Setenv("DOCKER_HOST", "unix:///a.sock")
	t.Setenv("FAKE_DEFAULT", "runc")
	if got := EffectiveRuntime(context.Background()); got != "runc" {
		t.Fatalf("first daemon: %q", got)
	}
	t.Setenv("DOCKER_HOST", "unix:///b.sock")
	t.Setenv("FAKE_DEFAULT", "runsc")
	if got := EffectiveRuntime(context.Background()); got != "runsc" {
		t.Errorf("second daemon: %q, want its own default", got)
	}
}

// A pull over an ssh:// DOCKER_HOST authenticates through the user's SSH agent: pullEnv keeps its
// socket then, and only then, and still nothing else of the caller's environment.
func TestPullEnvKeepsTheSSHAgent(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	t.Setenv("SAX_UNRELATED_SECRET", "x")
	t.Setenv("DOCKER_HOST", "ssh://you@bigbox")
	env := strings.Join(pullEnv(), "\n")
	if !strings.Contains(env, "SSH_AUTH_SOCK=/tmp/agent.sock") || strings.Contains(env, "SAX_UNRELATED_SECRET") {
		t.Errorf("pull env over ssh: %s", env)
	}
	t.Setenv("DOCKER_HOST", "unix:///var/run/docker.sock")
	if env := strings.Join(pullEnv(), "\n"); strings.Contains(env, "SSH_AUTH_SOCK") {
		t.Errorf("pull env over a socket holds the SSH agent: %s", env)
	}
}
