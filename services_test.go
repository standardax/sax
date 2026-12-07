package sax

import (
	"context"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
)

func emuService() Service {
	return Service{Name: "emu", Image: "vendor/emulator:1", Port: 9000, Env: map[string]string{"EMU_MODE": "test"}}
}

// {{service "emu"}} is the service's address on the run's network, in wordings and World.Env; an
// undeclared service is an error.
func TestServiceTemplate(t *testing.T) {
	w := World{Services: []Service{emuService()}, Env: map[string]string{"EMU_URL": `http://{{service "emu"}}/v1`}}
	env, err := renderEnv(w, "r", nil)
	if err != nil || env["EMU_URL"] != "http://emu:9000/v1" {
		t.Fatalf("World.Env %v, %v", env, err)
	}
	env, err = worldEnv(w)(runner.TemplateContext{RunID: "r", Services: map[string]string{"emu": "emu.internal:9000"}})
	if err != nil || env["EMU_URL"] != "http://emu.internal:9000/v1" {
		t.Fatalf("the runner's addresses %v, %v", env, err)
	}
	got, err := renderTemplate("w", `Use the emulator at {{service "emu"}}.`, withServices(templateFuncs("r", nil, nil, ""), serviceAddrs(w)), nil)
	if err != nil || got != "Use the emulator at emu:9000." {
		t.Fatalf("wording %q, %v", got, err)
	}
	if _, err := renderTemplate("w", `{{service "cache"}}`, withServices(templateFuncs("r", nil, nil, ""), serviceAddrs(w)), nil); err == nil ||
		!strings.Contains(err.Error(), `no service "cache" in World.Services`) {
		t.Fatalf("undeclared: %v", err)
	}
}

// validate checks services' names, images and ports; services and SetupFiles are otherwise
// supported.
func TestServiceFindings(t *testing.T) {
	c := supportedCase()
	c.World.Services = []Service{emuService(), {Name: "cache", Image: "redis:7", Port: 6379}}
	c.World.SetupFiles = "seed"
	if f := serviceFindings(c); len(f) > 0 {
		t.Fatalf("findings %q", f)
	}
	if m := unsupported(c); len(m) > 0 {
		t.Fatalf("unsupported %q", m)
	}
	c.World.Services = []Service{
		{Name: "EMU", Image: "vendor/emulator:1", Port: 9000},
		{Name: "browser", Image: "x", Port: 1},
		{Name: "cache", Port: 0},
		{Name: "cache", Image: "redis:7", Port: 6379},
	}
	f := strings.Join(serviceFindings(c), "\n")
	for _, want := range []string{`"EMU": want a name`, `"browser": the name is the run's own`, `"cache": no Image`, `"cache": Port must be`,
		`"cache": two services have this name`} {
		if !strings.Contains(f, want) {
			t.Errorf("missing %q in:\n%s", want, f)
		}
	}
}

// A backend without sidecars refuses a case with services, in validate and before a run.
func TestServicesNeedSidecars(t *testing.T) {
	b := capsBackend{name: "test-svc-nosidecars", caps: sandbox.Capabilities{StrictEgress: true, OfflineExec: true}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	c := refCase(map[string]string{"key": "K"})
	c.World.Services = []Service{emuService()}
	s := NewSuite(Product{}, Cases(c), SandboxBackend(b.name))
	f := strings.Join(validateWith(s, nil).findings, "\n")
	if !strings.Contains(f, "refs: uses services (the test-svc-nosidecars sandbox backend has no sidecars): a run refuses it") {
		t.Errorf("findings:\n%s", f)
	}
	_, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), SuiteDir: t.TempDir(), Launcher: fakeStart})
	if err == nil || !strings.Contains(err.Error(), "the sandbox can't support services") {
		t.Fatalf("got %v", err)
	}
}

// svcSidecars stand in for the run's sidecars.
type svcSidecars struct{}

func (svcSidecars) Exec(ctx context.Context, name string, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}
func (svcSidecars) Stop(context.Context) error { return nil }

// Through the public API: the service starts as a sidecar with its image, port and Env, and the
// wording reaches it at {{service "emu"}}.
func TestServicesEndToEnd(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	var started []sandbox.Sidecar
	l := launching(func(runner.Launch) (runner.Started, error) { return runner.Started{Session: fakeSess{}}, nil })
	l.Sidecars = func(ctx context.Context, cs []sandbox.Sidecar) (sandbox.Sidecars, error) {
		started = cs
		return svcSidecars{}, nil
	}
	c := Case{ID: "svc/e2e", Wordings: []Wording{{ID: "w", Text: `Add a user through the emulator at {{service "emu"}}.`}},
		World: World{Services: []Service{emuService()}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) },
	}
	v, rc, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 || started[0].Name != "emu" || started[0].Image != "vendor/emulator:1" || started[0].Env["EMU_MODE"] != "test" {
		t.Errorf("sidecars %+v", started)
	}
	if rc.Prompt != "Add a user through the emulator at emu:9000." {
		t.Errorf("prompt %q", rc.Prompt)
	}
	if !v.Passed() {
		t.Fatalf("verdict %+v", v)
	}
}
