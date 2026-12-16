//go:build docker || blindprobe

// BlindProbe is built only for tests: with the docker tag (this package's own test) or the
// blindprobe tag (a sandbox backend's module, such as backends/modal, testing itself).

package runner

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/proxyenv"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxmod"
	"github.com/standardax/sax/internal/verdict"
)

// BlindEnv is the backend BlindProbe probes.
type BlindEnv struct {
	// Sandbox is the backend's name ("" for docker), Image the agent's image, and Harness the
	// harness whose configuration the run writes into the agent's home ("" for claude-code).
	Sandbox, Image, Harness string
	// SaxDir is sax's module directory: the vendor's suite replaces sax with it.
	SaxDir string
	// Baseline is what script prints, run as the agent in a fresh environment of Image with no
	// network: what the image holds before a run adds anything.
	Baseline func(t *testing.T, script string) string
	// After, if set, checks more from inside (sh runs a script as the agent) and of the instance.
	After func(t *testing.T, sh func(script string) string, sb sandbox.Instance)
}

// BlindProbe checks that an agent can't learn from its environment who's measured, that it's sax
// measuring, or whose machine it is: a run whose run folder, suite and case are named after a
// vendor, with a starting repo, a skill and a local MCP server (where the backend runs one), is
// probed from inside as the agent. Its mounts, its environment (and its first process's), its hostname and hosts, what its
// proxy's name resolves back to, the CA it trusts, and every file sax added under /etc, /opt,
// /usr/local, /run, /var/lib, the workspace and the home (env.Baseline is the image without the
// run), and the inbox address the default provider gives the run, name none of the vendor, sax,
// standardax, the run folder or the host user.
func BlindProbe(t *testing.T, env BlindEnv) {
	t.Helper()
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	suite := blindSuite(t, env.SaxDir)
	runDir := filepath.Join(t.TempDir(), "acmevendor-pick")
	harness := env.Harness
	if harness == "" {
		harness = harnessapi.Default
	}
	spec := Spec{CaseID: "acmevendor/use/acmevendor-checkout", RunDir: runDir, SuiteDir: suite, WordingID: "plain",
		Harness: harness, Model: harnessapi.DefaultsOf(harness).Model, KeyEnv: "ANTHROPIC_API_KEY", Image: env.Image, Sandbox: env.Sandbox}
	spec.Repo = "repo"
	spec.Skills = []Skill{{Name: "notes", Dir: "skills/notes"}}
	if b, err := sandbox.Lookup(env.Sandbox); err == nil && len(b.Capabilities().Missing(LocalMCPNeeds)) == 0 {
		spec.MCP = []MCPServerSpec{{Name: "notes", Cmd: []string{"node", "-e", "process.stdin.resume()"}}}
	}

	markers := []string{"acmevendor", "sax", "standardax", filepath.Base(runDir)}
	if u, err := user.Current(); err == nil && len(u.Username) > 2 {
		markers = append(markers, u.Username)
	}
	if u := os.Getenv("USER"); len(u) > 2 {
		markers = append(markers, u)
	}
	leaks := func(what, text string) {
		t.Helper()
		lower := strings.ToLower(text)
		for _, m := range markers {
			if strings.Contains(lower, strings.ToLower(m)) {
				t.Errorf("%s names %q:\n%s", what, m, text)
			}
		}
	}

	probed := false
	hooks := Hooks{
		Drive: func(h Handle) {
			r := h.(handle).r
			if err := r.startSandbox(map[string]any{}, nil); err != nil {
				t.Errorf("starting the sandbox: %v", err)
				return
			}
			probed = true
			ctx := r.ctx
			sh := func(script string) string {
				t.Helper()
				res, err := r.sb.Exec(ctx, []string{"sh", "-c", script}, sandbox.ExecOptions{})
				if err != nil {
					t.Fatalf("%s: %v", script, err)
				}
				return string(res.Stdout) + string(res.Stderr)
			}
			if who := strings.TrimSpace(sh("id -un")); who != "agent" {
				t.Errorf("the probe runs as %q", who)
			}
			for _, f := range []string{"/proc/self/mountinfo", "/proc/mounts", "/etc/hostname", "/etc/hosts", "/proc/1/cmdline"} {
				leaks(f, sh("cat "+f))
			}
			leaks("the environment", sh("env"))
			leaks("the first process's environment", sh("tr '\\0' '\\n' < /proc/1/environ"))
			checkHarnessKey(t, r, sh)
			leaks("the hostname", sh("hostname"))
			// Docker's DNS answers a reverse lookup with the container's and network's names.
			leaks("the proxy's name", sh(`ip=$(getent hosts proxy | cut -d' ' -f1); echo "$ip"; getent hosts "$ip"`))

			// The CA the agent trusts: where it is, what's there, and what it says it is.
			caDir := strings.TrimSpace(sh(`dirname "$NODE_EXTRA_CA_CERTS"`))
			leaks("the CA's paths", sh(`echo "$NODE_EXTRA_CA_CERTS $SSL_CERT_FILE"; ls -la "`+caDir+`"`))
			subject := sh(`openssl x509 -noout -subject -issuer -in "$NODE_EXTRA_CA_CERTS"`)
			if !strings.Contains(subject, proxyenv.CACommonName) || strings.Contains(strings.ToLower(subject), "proxy") {
				t.Errorf("the CA: %s", subject)
			}
			leaks("the CA's subject", subject)
			// The bundle is the image's own roots plus that CA, nothing more (a newline between
			// them, as sandbox.InstallCA writes it).
			if got := sh(`{ cat /etc/ssl/certs/ca-certificates.crt; echo; cat "$NODE_EXTRA_CA_CERTS"; } | cmp - "$SSL_CERT_FILE" && echo same`); !strings.Contains(got, "same") {
				t.Errorf("the bundle isn't the system roots plus the CA: %s", got)
			}
			// No file sax added names them, nor any path it made.
			// The long markers in any file; "sax", which a binary's bytes may hold by chance, in text.
			dirs := "/etc /opt /usr/local /run /var/lib /work /home/agent"
			var greps []string
			for _, m := range markers[2:] {
				greps = append(greps, "-e "+shellQuote(m))
			}
			grep := "{ grep -rliF " + strings.Join(greps, " ") + " -e acmevendor " + dirs + "; grep -rliIF -e sax " + dirs + "; } 2>/dev/null | grep -v '^" + caDir + "/' | sort -u"
			var names []string
			for _, m := range markers {
				names = append(names, "-iname "+shellQuote("*"+m+"*"))
			}
			find := "find / -xdev \\( -path /proc -o -path /sys \\) -prune -o \\( " + strings.Join(names, " -o ") + " \\) -print 2>/dev/null | sort"
			for _, c := range []struct{ what, script string }{{"files", grep}, {"paths", find}} {
				added := addedLines(env.Baseline(t, c.script), sh(c.script))
				if len(added) > 0 {
					t.Errorf("%s the run added that name the vendor, sax, the run folder or the user:\n%s", c.what, strings.Join(added, "\n"))
				}
			}
			// An inbox address a wording hands the agent ({{inbox "customer"}}), as the default
			// provider makes it for this run, names none of them either.
			d, cfg, err := inbox.Lookup("")
			if err != nil {
				t.Fatal(err)
			}
			p, err := d.Open(ctx, inbox.Env{Config: cfg, Sidecar: func(context.Context, string, []string) (sandbox.ExecResult, error) {
				return sandbox.ExecResult{}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			in, err := p.Create(ctx, r.rec.RunID, "customer")
			if err != nil {
				t.Fatal(err)
			}
			leaks("a prompt's inbox address", "Email the receipt to "+in.Address+".")
			if env.After != nil {
				env.After(t, sh, r.sb)
			}
		},
		Judge: func(ctx context.Context, r *rec.Record, j JudgeHandle) verdict.Run { return verdict.Run{} },
	}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := harnessapi.Lookup(harness); d.KeyInEnv != "" && !slices.Contains(res.Verdict.Notes, d.KeyInEnv) {
		t.Errorf("%s keeps its key in the environment, and the run doesn't note it", harness)
	}
	if !probed {
		t.Fatal("the sandbox never started")
	}
}

// checkHarnessKey checks, as the agent, that neither environment holds a harness's key variable
// or the run's harness key, unless the harness reads its key only from its variable (KeyInEnv):
// then that one alone, in the commands' environment. A harness that reads it from its own
// configuration finds it in a file of the home only the agent may read.
func checkHarnessKey(t *testing.T, r *run, sh func(string) string) {
	t.Helper()
	if r.harnessKey() == "" {
		t.Fatal("the run has no harness key to look for")
	}
	// No harness's key variable, nor the run's harness key, in either environment, unless
	// the harness reads its key only from its variable (KeyInEnv): then that one alone.
	keyVar, _ := r.h.Key(r.spec.Model, r.spec.ProviderURL)
	for what, out := range map[string]string{"the environment": sh("env"), "the first process's environment": sh("tr '\\0' '\\n' < /proc/1/environ")} {
		for _, line := range strings.Split(out, "\n") {
			k, _, _ := strings.Cut(line, "=")
			keyed := slices.Contains(harnessapi.KeyVars(), k) || strings.Contains(line, r.harnessKey())
			if keyed && (r.h.KeyInEnv == "" || k != keyVar) {
				t.Errorf("%s holds the harness's key or a key variable: %s", what, k)
			}
		}
		// (The sandbox hands its exec environment to each command, not to its first process.)
		if r.h.KeyInEnv != "" && what == "the environment" && !strings.Contains(out, keyVar+"="+r.harnessKey()) {
			t.Errorf("%s lacks %s, which %s reads its key from", what, keyVar, r.h.Name)
		}
	}
	if r.h.WriteKey != nil {
		// The file holding the key is the agent's alone.
		files := strings.Fields(sh("grep -rlF -- " + shellQuote(r.harnessKey()) + " /home/agent"))
		if len(files) == 0 {
			t.Errorf("%s reads its key from its configuration, and no file in the home holds it", r.h.Name)
		}
		for _, f := range files {
			if got := strings.TrimSpace(sh("stat -c %a " + shellQuote(f))); got != "600" {
				t.Errorf("%s holds the key with mode %s", f, got)
			}
		}
	}
}

// addedLines is what out lists that base doesn't: what the run added.
func addedLines(base, out string) []string {
	have := map[string]bool{}
	for _, l := range strings.Split(base, "\n") {
		have[l] = true
	}
	var added []string
	for _, l := range strings.Split(out, "\n") {
		if l != "" && !have[l] {
			added = append(added, l)
		}
	}
	sort.Strings(added)
	return added
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// blindSuite writes the vendor's suite for BlindProbe: a module of its own (the proxy and the tap
// are built there, so it carries sax's dependencies and their go.sum lines), a starting repo and
// a skill.
func blindSuite(t *testing.T, saxDir string) string {
	t.Helper()
	suite := filepath.Join(t.TempDir(), "acmevendor")
	mod, sum, err := saxmod.Checkout("example.com/acmevendor", saxDir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":                  string(mod),
		"repo/README.md":          "# shop\n\nA small web shop.\n",
		"repo/src/app.js":         "console.log('shop')\n",
		"skills/notes/SKILL.md":   "---\nname: notes\ndescription: Take notes.\n---\nWrite notes in notes.md.\n",
		"skills/notes/example.md": "An example note.\n",
	}
	if sum != nil {
		files["go.sum"] = string(sum)
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(suite, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(suite, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return suite
}
