package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// svcSidecars stand in for a backend's sidecars with what services use: Exec (health) and Logs.
// Everything it does is logged in order.
type svcSidecars struct {
	mu      sync.Mutex
	log     *[]string
	started []sandbox.Sidecar
	health  func(name string, n int) sandbox.ExecResult
	exec    func(name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error)
	checks  map[string]int
}

func (s *svcSidecars) logf(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*s.log = append(*s.log, fmt.Sprintf(format, args...))
}

func (s *svcSidecars) start(ctx context.Context, c sandbox.Sidecar) error {
	s.logf("start %s", c.Name)
	s.mu.Lock()
	s.started = append(s.started, c)
	s.mu.Unlock()
	return sandbox.WaitHealthy(ctx, c, func(ctx context.Context, argv []string) (sandbox.ExecResult, error) {
		s.mu.Lock()
		s.checks[c.Name]++
		n := s.checks[c.Name]
		s.mu.Unlock()
		if s.health != nil {
			return s.health(c.Name, n), nil
		}
		return sandbox.ExecResult{}, nil
	}, nil)
}

func (s *svcSidecars) Exec(ctx context.Context, name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if s.exec != nil {
		return s.exec(name, argv, opt)
	}
	return sandbox.ExecResult{}, nil
}
func (s *svcSidecars) Stop(ctx context.Context) error { s.logf("sidecars stop"); return nil }
func (s *svcSidecars) Logs(ctx context.Context, name string) ([]byte, error) {
	s.logf("logs %s", name)
	return []byte("LOG: " + name + " ready, password " + svcSecret + "\n"), nil
}

// svcSecret is a credential's real value, which a service's logs may hold.
const svcSecret = "sk_live_servicesecret_0123456789"

// svcInstance is the stand-in's sandbox, logging its Stop.
type svcInstance struct {
	*fakeInstance
	log func(string, ...any)
}

func (i svcInstance) Stop(ctx context.Context) error {
	i.log("sandbox stop")
	return i.fakeInstance.Stop(ctx)
}

// svcRun is a run of a case with an emulator service emu and a Redis service cache.
func svcRun(t *testing.T) (Spec, *svcSidecars, *[]string) {
	t.Helper()
	var log []string
	sc := &svcSidecars{log: &log, checks: map[string]int{}}
	spec := testSpec(t, "x/services")
	t.Setenv("SAX_TEST_SVC_SECRET", svcSecret)
	spec.Credentials = []CredentialSpec{{Name: "vendor", Flow: FlowStatic, Secrets: map[string]string{"key": "SAX_TEST_SVC_SECRET"},
		AgentEnv: map[string]string{"key": "VENDOR_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}}}
	spec.Services = []ServiceSpec{
		{Name: "emu", Image: "vendor/emulator:1", Port: 9000, Env: map[string]string{"EMU_ADMIN_TOKEN": "emu-throwaway"}},
		{Name: "cache", Image: "redis:7", Port: 6379},
	}
	spec.RenderEnv = func(tc TemplateContext) (map[string]string, error) {
		return map[string]string{"EMU_URL": "http://" + tc.Services["emu"] + "/v1"}, nil
	}
	inst := &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}}
	spec.Launcher = &Launcher{
		Sidecars: func(ctx context.Context, cs []sandbox.Sidecar) (sandbox.Sidecars, error) {
			for _, c := range cs {
				if err := sc.start(ctx, c); err != nil {
					return nil, err
				}
			}
			return sc, nil
		},
		Start: func(ctx context.Context, l Launch) (Started, error) {
			sc.logf("sandbox start")
			return Started{Session: &fakeSess{}, Instance: svcInstance{fakeInstance: inst, log: sc.logf}}, nil
		},
	}
	return spec, sc, &log
}

// Services start in the run's sidecar group before Reset, each capped and with a health check,
// their Env only theirs; World.Env sees their addresses; every service's logs are kept, redacted,
// before the sidecars go after the sandbox: on a normal run, a panic in Cleanup and an interrupt.
func TestServiceLifecycle(t *testing.T) {
	for _, how := range []string{"normal", "panic", "interrupt"} {
		t.Run(how, func(t *testing.T) {
			spec, sc, log := svcRun(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var guardServices map[string]string
			hooks := Hooks{
				Reset: func(SetupHandle) error { sc.logf("reset"); return nil },
				Drive: func(h Handle) {
					h.Start("go", nil, nil)
					if how == "interrupt" {
						cancel()
					}
				},
				Judge: passIfReplies,
			}
			spec.RenderGuards = func(tc TemplateContext) ([]proxy.Guard, error) { guardServices = tc.Services; return nil, nil }
			if how == "panic" {
				hooks.Cleanup = func(SetupHandle, *rec.Record) error { panic("cleanup blew up") }
			}
			func() {
				defer func() {
					if p := recover(); (p != nil) != (how == "panic") {
						t.Errorf("panic %v", p)
					}
				}()
				_, _ = Run(ctx, spec, hooks)
			}()
			got := strings.Join(*log, ", ")
			want := "start emu, start cache, reset, sandbox start"
			if !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "logs emu, logs cache, sandbox stop, sidecars stop") &&
				!strings.HasSuffix(got, "sandbox stop, logs emu, logs cache, sidecars stop") {
				t.Errorf("order: %s", got)
			}
			if guardServices["emu"] != "emu:9000" || guardServices["cache"] != "cache:6379" {
				t.Errorf("the guards' template context: %v", guardServices)
			}
			emu, cache := sc.started[0], sc.started[1]
			if emu.Memory != ServiceMemory || cache.Memory != ServiceMemory || emu.HealthTimeout != ServiceHealthTimeout ||
				!slices.Equal(emu.CapAdd, sandbox.SidecarCaps) || emu.Env["EMU_ADMIN_TOKEN"] != "emu-throwaway" {
				t.Errorf("the emu sidecar: %+v", emu)
			}
			if !strings.Contains(strings.Join(emu.Health, " "), ":2328:0A)") || !strings.Contains(strings.Join(cache.Health, " "), ":18EB:0A)") {
				t.Errorf("health checks: %q, %q", emu.Health, cache.Health)
			}
			for _, f := range []string{"emu.log", "cache.log"} {
				b, err := os.ReadFile(filepath.Join(spec.RunDir, ServicesSnap, f))
				if err != nil || strings.Contains(string(b), svcSecret) || !strings.Contains(string(b), "ready") {
					t.Errorf("%s: %q %v", f, b, err)
				}
			}
		})
	}
}

// The agent's environment gets a service's address through World.Env, never the service's own Env.
func TestServiceEnvStaysTheService(t *testing.T) {
	spec, _, _ := svcRun(t)
	suite := t.TempDir()
	if err := os.MkdirAll(filepath.Join(suite, "ref"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &fakeBackend{name: "fake-svc-env", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true},
		inst: &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	spec.Launcher.Start = nil // the backend starts the sandbox; the stand-in, the sidecars
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", b.name
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if res.Record.Incomplete != "" {
		t.Fatal(res.Record.Incomplete)
	}
	env := b.spec.Env
	if env["EMU_URL"] != "http://emu:9000/v1" || b.spec.Sidecars == nil {
		t.Fatalf("the sandbox: %v", b.spec)
	}
	for k, v := range env {
		if strings.HasPrefix(k, "EMU_ADMIN") || v == "emu-throwaway" {
			t.Errorf("the agent got the service's %s", k)
		}
	}
}

// A service that never gets healthy fails the run before Reset, naming it, and what started is
// removed.
func TestServiceHealthTimeout(t *testing.T) {
	spec, sc, log := svcRun(t)
	sc.health = func(name string, n int) sandbox.ExecResult {
		if name == "emu" {
			return sandbox.ExecResult{ExitCode: 2, Stderr: []byte("no response")}
		}
		return sandbox.ExecResult{}
	}
	old := serviceHealthTimeout
	serviceHealthTimeout = 50 * time.Millisecond
	t.Cleanup(func() { serviceHealthTimeout = old })
	reset := false
	_, err := Run(context.Background(), spec, Hooks{Reset: func(SetupHandle) error { reset = true; return nil }, Drive: startOnly})
	if err == nil || !strings.Contains(err.Error(), "sidecar emu wasn't healthy within 50ms") || !strings.Contains(err.Error(), "no response") || reset {
		t.Fatalf("err %v, reset %v", err, reset)
	}
	if got := strings.Join(*log, ", "); got != "start emu" {
		t.Fatalf("log %s", got)
	}
}

// rootInstance is a fakeInstance that runs commands as root: it keeps /setup's files while they're
// there, so the agent's commands see them only then.
type rootInstance struct {
	*fakeInstance
	log *[]string
}

func (i rootInstance) ExecRoot(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	script := argv[len(argv)-1]
	if argv[0] != "/bin/sh" || opt.Env["PATH"] != sandbox.SystemPath || opt.Env["LD_PRELOAD"] != "" {
		// Root's commands never go through the case's PATH or loader variables.
		*i.log = append(*i.log, fmt.Sprintf("root: %q with PATH %q", argv[0], opt.Env["PATH"]))
	}
	switch {
	case strings.Contains(script, "tar -x"):
		b, _ := io.ReadAll(opt.StdinStream)
		*i.log = append(*i.log, fmt.Sprintf("root: put %d bytes", len(b)))
		i.files[SetupDir+"/seed.sql"] = "insert into users values (1);\n"
	case strings.HasPrefix(script, "/bin/rm -rf "+SetupDir):
		*i.log = append(*i.log, "root: remove")
		delete(i.files, SetupDir+"/seed.sql")
	}
	return sandbox.ExecResult{}, nil
}

func (i rootInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	i.mu.Lock()
	_, seen := i.files[SetupDir+"/seed.sql"]
	*i.log = append(*i.log, fmt.Sprintf("agent: %s (setup files: %v)", argv[0], seen))
	i.mu.Unlock()
	return i.fakeInstance.Exec(ctx, argv, opt)
}

type rootBackend struct {
	*fakeBackend
	inst sandbox.Instance
}

func (b *rootBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	if _, err := b.fakeBackend.Start(ctx, s); err != nil {
		return nil, err
	}
	return b.inst, nil
}

// World.SetupFiles are put in as root before Prepare and removed as root after it: Prepare sees
// them, the agent's turns don't; a backend that can't run commands as root fails the run.
func TestSetupFilesOnlyForPrepare(t *testing.T) {
	suite := t.TempDir()
	for p, body := range map[string]string{"ref/start.sh": "#!/bin/bash\n", "seed/seed.sql": "insert into users values (1);\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(suite, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(suite, p), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var log []string
	inst := &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}}
	b := &rootBackend{fakeBackend: &fakeBackend{name: "fake-root", caps: sandbox.Capabilities{StrictEgress: true, RootExec: true}, inst: inst},
		inst: rootInstance{fakeInstance: inst, log: &log}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	spec := testSpec(t, "x/setup")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox = suite, true, "ref", b.name
	spec.SetupFiles, spec.Prepare = "seed", [][]string{{"psql", "-f", "/setup/seed.sql"}}
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if res.Record.Incomplete != "" {
		t.Fatal(res.Record.Incomplete)
	}
	got := strings.TrimPrefix(strings.Join(log, ", "), "agent: /bin/df (setup files: false), agent: /bin/date (setup files: false), ") // the storage and clock checks
	after, _ := strings.CutPrefix(got[strings.Index(got, "root: remove"):], "root: remove")
	if !strings.HasPrefix(got, "root: put ") || !strings.Contains(got, "agent: psql (setup files: true), root: remove") ||
		!strings.Contains(after, "agent: bash (setup files: false)") || strings.Contains(after, "true") {
		t.Fatalf("order: %s", got)
	}

	plain := &fakeBackend{name: "fake-noroot", caps: sandbox.Capabilities{StrictEgress: true},
		inst: &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}}}
	sandbox.Register(plain)
	t.Cleanup(func() { sandbox.Unregister(plain.name) })
	spec.RunDir, spec.Sandbox = t.TempDir(), plain.name
	res, err = Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Record.Incomplete, "can't run commands as root") {
		t.Fatalf("incomplete %q", res.Record.Incomplete)
	}
}

// A run that ends before its sandbox starts (Reset fails) still keeps its services' logs: the
// backend's capabilities are known once the sidecars start.
func TestServiceLogsKeptWhenResetFails(t *testing.T) {
	spec, _, log := svcRun(t)
	hooks := Hooks{Reset: func(SetupHandle) error { return fmt.Errorf("reset failed") }, Drive: startOnly, Judge: passIfReplies}
	res, _ := Run(context.Background(), spec, hooks)
	got := strings.Join(*log, ", ")
	if !strings.Contains(got, "logs emu") || strings.Contains(got, "sandbox start") {
		t.Errorf("log %s", got)
	}
	if strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "can't read their logs") {
		t.Errorf("notes %q", res.Verdict.Notes)
	}
}
