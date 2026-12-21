package runner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/secrets"
)

// Launch is what a stand-in for Docker (Launcher.Start) is told about the run, with the proxy's
// config (real values, the guards rendered), for a stand-in that runs a proxy itself.
type Launch struct {
	RunID, RunDir         string
	Image, Harness, Model string
	ProxyConfig           []byte
	// HandedOver gives the variables Session.Handover has given the agent so far, which a
	// stand-in's turns should run with.
	HandedOver func() (map[string]string, error)
}

// Started is what Launcher.Start returns: the session that plays the turns, how to stop the agent
// for good (nil for nothing), and the record's workspace folder ("" for none; with no sandbox
// nothing is snapshotted, so a test whose Check reads the workspace gives "work"). Instance, if
// set, is the stand-in's sandbox: the run reads the proxy's files through it and stops it.
type Started struct {
	Session   Session
	Kill      func()
	Workspace string
	Instance  sandbox.Instance
}

// startSandbox starts the world, step by step: the proxy's config, the agent's environment, the
// sandbox, what follows its launch, Prepare, the pre-flight, the start snapshot, the local MCP
// servers' sidecars, and the session.
func (r *run) startSandbox(vars map[string]any, given []string) error {
	for _, name := range given {
		if _, ok := r.store.creds[name]; !ok {
			return fmt.Errorf("Give: credential %q isn't declared in the world", name)
		}
		if err := r.toolsOnlyCredential(name, "Give"); err != nil {
			return err
		}
		r.given[name] = true
		r.rec.Given = append(r.rec.Given, name)
	}
	// The record keeps the image the agent's container is launched from: offline Exec and
	// sax judge run in it.
	image := r.agentImage()
	r.rec.Image = image
	tc := TemplateContext{RunID: r.rec.RunID, RunDate: r.rec.RunDay(), State: r.rec.State, Vars: vars, Inboxes: r.inboxAddresses(), Services: ServiceAddrs(r.spec.Services),
		Keyless: r.spec.Keyless}
	pcfg, guards, err := r.proxyConfig(tc)
	if err != nil {
		return err
	}
	mcpMounts, err := r.setupMCP()
	if err != nil {
		return err
	}
	if l := r.spec.Launcher; l != nil && l.Start != nil {
		return r.launchStandIn(l, image, pcfg, guards)
	}
	env, wenv, err := r.agentEnv()
	if err != nil {
		return err
	}
	sb, err := r.launch(image, pcfg, env, vars, mcpMounts)
	if err != nil {
		return err
	}
	if err := r.afterLaunch(sb); err != nil {
		return err
	}
	if err := r.prepare(sb); err != nil {
		return err
	}
	if err := r.preflight(sb); err != nil {
		return err
	}
	r.listTools(sb)
	if err := r.startSnapshot(); err != nil {
		return err
	}
	if err := r.initMCP(guards, wenv); err != nil {
		return err
	}
	r.newSession(sb)
	return nil
}

// launchStandIn starts a test's stand-in for the sandbox (Launcher.Start) in place of a backend,
// then the local MCP servers' sidecars (Launcher.Sidecars' stand-in) as a backend's run does.
func (r *run) launchStandIn(l *Launcher, image string, pcfg []byte, guards []proxy.Guard) error {
	if r.spec.Replay != nil && len(r.spec.Replay.Files) > 0 {
		return fmt.Errorf("a candidate's files are placed by a sandbox backend, not a stand-in")
	}
	st, err := l.Start(r.ctx, Launch{RunID: r.rec.RunID, RunDir: r.runDir, Image: image, Harness: r.spec.Harness, Model: r.spec.Model, ProxyConfig: pcfg,
		HandedOver: r.handoverEnv})
	if err != nil {
		return err
	}
	r.sess = st.Session
	if st.Instance != nil {
		r.sb = st.Instance
		r.waitSource.Store(&waitSource{sb: st.Instance, skew: r.clockSkew})
		r.caps = sandbox.Implemented(st.Instance, r.sidecars) // a stand-in claims what it implements
		if r.sess == nil {
			// The stand-in's sandbox with the harness's own session.
			r.sess = r.harnessSession(turnSandbox{Instance: st.Instance, r: r})
		}
	}
	if st.Workspace != "" {
		r.rec.Workspace = st.Workspace
	}
	if st.Kill != nil {
		r.setKill(st.Kill)
	}
	if st.Instance != nil {
		r.listTools(st.Instance)
	}
	if !r.mcpLocal() {
		return nil
	}
	wenv, err := r.worldEnv()
	if err != nil {
		return err
	}
	return r.initMCP(guards, wenv)
}

// agentEnv is the agent's environment: the harness's key (only for a harness that reads it from
// nowhere else, Def.KeyInEnv), World.Env (wenv, rendered, also the
// local MCP servers'), the inbox's and the browser's variables, the given credentials' agent
// variables, and PATH with sax-ref's and a candidate's overrides first. Nothing in it names sax,
// the suite or the case: reference scripts and grading get those through their own Exec's
// environment (runnerEnv).
func (r *run) agentEnv() (env, wenv map[string]string, err error) {
	env = map[string]string{}
	// Only a harness that reads its key from nowhere else gets it in the environment, which every
	// command the agent runs inherits (guarantees.md): the rest read it from their own
	// configuration (WriteKey) or command line (KeyOnCommandLine).
	if keyVar, _ := r.h.Key(r.spec.Model, r.spec.ProviderURL); r.harnessKey() != "" && keyVar != "" && r.h.KeyInEnv != "" {
		env[keyVar] = r.harnessKey()
		r.noteOnce(r.h.KeyInEnv)
	}
	if wenv, err = r.worldEnv(); err != nil {
		return nil, nil, err
	}
	for k, v := range wenv {
		if owned := r.runnerOwned(k); owned != "" {
			return nil, nil, fmt.Errorf("World.Env can't set %s: %s", k, owned)
		}
		env[k] = v
	}
	r.smtpEnv(env)
	if r.spec.Browser {
		env[AgentBrowserVar] = BrowserWS
	}
	for _, name := range sortedKeys(r.given) {
		vars, err := r.credEnv(name, false)
		if err != nil {
			return nil, nil, err
		}
		for k, v := range vars {
			env[k] = v
		}
	}
	if r.spec.Reference {
		env["PATH"] = withSaxBin(env["PATH"]) // sax-ref first, before World.Env's PATH
	}
	if r.usesOverrides() {
		env["PATH"] = withOverrides(env["PATH"])
	}
	r.agentPath = env["PATH"]
	return env, wenv, nil
}

// worldEnv is World.Env, rendered (nil for none).
func (r *run) worldEnv() (map[string]string, error) {
	if r.spec.RenderEnv == nil {
		return nil, nil
	}
	return r.spec.RenderEnv(TemplateContext{RunID: r.rec.RunID, RunDate: r.rec.RunDay(), Inboxes: r.inboxAddresses(), Services: ServiceAddrs(r.spec.Services),
		Keyless: r.spec.Keyless})
}

// launch starts the sandbox on the run's backend, once it's shown it can do what the run needs:
// the proxy with pcfg, and the agent's container with env and its mounts (the reference
// scripts', the person's, the MCP servers' and the candidate's files).
func (r *run) launch(image string, pcfg []byte, env map[string]string, vars map[string]any, mcpMounts []Mount) (sandbox.Instance, error) {
	backend, err := sandbox.Lookup(r.spec.Sandbox)
	if err != nil {
		return nil, err
	}
	// What the backend guarantees on this host now (a Docker daemon's runtime and configuration
	// decide its process trace), with why a claim that depends on the host isn't made.
	caps, notes, err := sandbox.CapabilitiesOn(r.ctx, backend)
	if err != nil {
		return nil, fmt.Errorf("reading what the %s sandbox backend can do on this host: %w", backend.Name(), err)
	}
	r.caps = caps
	for _, n := range notes {
		r.noteOnce(n)
	}
	if !r.caps.ProcessLimit {
		r.noteOnce(fmt.Sprintf("the %s sandbox backend doesn't cap the agent's processes: -agent-resources' pids doesn't apply there (its memory and CPUs do)", backend.Name()))
	}
	if r.spec.Replay.NeedsMounts() && !r.caps.ProxyMounts {
		return nil, fmt.Errorf("the %s sandbox backend has no proxy mounts, which sax fix's cassette and -pages need", backend.Name())
	}
	if r.spec.SetupFiles != "" && !r.caps.RootExec {
		return nil, fmt.Errorf("World.SetupFiles: the %s sandbox backend can't run commands as root, which putting them in and taking them out needs", backend.Name())
	}
	if r.hooks.Grade != nil && !r.caps.RootExec {
		return nil, fmt.Errorf("Grade: the %s sandbox backend can't run commands as root, which locking the grading snapshot away from the agent needs", backend.Name())
	}
	if r.sidecars != nil {
		if err := sandbox.CheckSidecarGroup(r.caps, r.sidecars); err != nil {
			return nil, err
		}
	}
	mounts, err := r.referenceMounts(vars)
	if err != nil {
		return nil, err
	}
	pm, err := r.personMounts(env)
	if err != nil {
		return nil, err
	}
	var sm []sandbox.Mount
	for _, m := range append(append(mounts, pm...), mcpMounts...) {
		sm = append(sm, sandbox.Mount(m))
	}
	// The candidate's files, the agent's container's alone, copied in as it starts (before Prepare).
	cm, unstage, err := r.candidateMounts(sm, r.runDir)
	if err != nil {
		return nil, err
	}
	defer unstage()
	listing, _ := r.listsTools()
	sb, err := backend.Start(r.ctx, sandbox.Spec{
		RunDir:      r.runDir,
		Image:       image,
		BuildDir:    r.spec.SuiteDir,
		ProxyConfig: pcfg,
		Workspace:   filepath.Join(r.runDir, "work"),
		Home:        filepath.Join(r.runDir, "home"),
		Env:         env,
		Mounts:      append(sm, cm...),
		ProxyMounts: r.replayMounts(),
		MCPTap:      r.mcpLocal() || (r.h.ToolsOnly && len(r.spec.MCP) > 0) || listing,
		Resources:   r.spec.Resources,
		Sidecars:    r.sidecars,
		Deadline:    r.containerDeadline(),
	})
	if err != nil {
		return nil, fmt.Errorf("starting the sandbox: %w", err)
	}
	r.sb = sb
	if err := sandbox.CheckInstance(r.caps, sb); err != nil {
		return nil, err
	}
	if rt, ok := sb.(interface{ Runtime() string }); ok {
		r.rec.SandboxRuntime = rt.Runtime()
	}
	return sb, nil
}

// afterLaunch is what follows the sandbox's start: its storage noted, how to kill the agent, the
// clock's skew, and the browser handed the proxy's CA.
func (r *run) afterLaunch(sb sandbox.Instance) error {
	r.noteStorage(r.ctx)
	r.setKill(func() {
		kctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = sb.Kill(kctx)
	})
	r.measureSkew(sb)
	r.waitSource.Store(&waitSource{sb: sb, skew: r.clockSkew})
	return r.startBrowser(r.ctx)
}

// prepare runs World.Prepare, with World.SetupFiles in place for it alone, then installs the
// candidate's packages.
func (r *run) prepare(sb sandbox.Instance) error {
	if err := r.putSetupFiles(sb); err != nil {
		return err
	}
	for _, cmd := range r.spec.Prepare {
		res, err := sb.Exec(r.ctx, cmd, sandbox.ExecOptions{})
		if err != nil || res.ExitCode != 0 {
			return fmt.Errorf("prepare %q: exit %d %v: %s", strings.Join(cmd, " "), res.ExitCode, err,
				tailN(r.redact(res.Stderr), 2<<10)) // redacted whole, then cut: no value split at the cut
		}
	}
	if err := r.removeSetupFiles(sb); err != nil {
		return err
	}
	return r.installPackages(sb)
}

// startSnapshot marks where the session's requests begin and snapshots /work as the session
// finds it (RunDir/start).
func (r *run) startSnapshot() error {
	if len(r.spec.Prepare) > 0 || (r.spec.Replay != nil && len(r.spec.Replay.Packages) > 0) || len(r.rec.Preflight) > 0 {
		// The proxy's requests up to now are Prepare's and the pre-flight's, not the first turn's.
		r.prepareEnd = time.Since(r.rec.Started)
	}
	start := filepath.Join(r.runDir, "start")
	if err := r.snapshot(r.ctx, sandbox.AgentWork, start, "start", "start snapshot of /work", nil); err != nil {
		return err
	}
	if !r.spec.KeepDependencies {
		// The target beside each Cargo.toml the start has is left out, here and in every later copy
		// of /work, and no other (targetRule).
		targets, err := cargoTargets(start)
		if err != nil {
			return fmt.Errorf("deciding which target folders the snapshots leave out: %w", err)
		}
		for _, rel := range pruneDependencies(start, targets) {
			r.omitted.add("start/" + rel)
		}
		r.startTargets = targets
	}
	r.rec.StartWorkspace = "start"
	return nil
}

// newSession is the session that plays the turns in sb: the harness's, or the reference
// scripts' in a reference run.
func (r *run) newSession(sb sandbox.Instance) {
	if r.spec.Reference {
		r.sess = &referenceSession{r: r}
		return
	}
	r.sess = r.harnessSession(turnSandbox{Instance: sb, r: r})
}

// agentImage is the image the agent's environment runs: the spec's, or the harness's default.
func (r *run) agentImage() string {
	if r.spec.Image != "" {
		return r.spec.Image
	}
	return r.h.Defaults.Image
}

// AgentBrowserVar is the agent's variable holding World.Browser's Playwright websocket (reference
// scripts and grading also get it as SAX_BROWSER_WS).
const AgentBrowserVar = "BROWSER_WS_ENDPOINT"

// runnerEnv is what the runner tells the commands it runs itself in the agent's container
// (reference scripts and grading), never the agent: the run and case IDs, the run's date, and SAX_SMTP_HOST,
// SAX_SMTP_PORT and SAX_BROWSER_WS when the world has them.
func (r *run) runnerEnv() map[string]string {
	env := map[string]string{"SAX_RUN_ID": r.rec.RunID, "SAX_RUN_DATE": r.rec.RunDay(), "SAX_CASE": r.spec.CaseID}
	if r.mail.smtp != "" {
		env["SAX_SMTP_HOST"], env["SAX_SMTP_PORT"], _ = strings.Cut(r.mail.smtp, ":")
	}
	if r.spec.Browser {
		env["SAX_BROWSER_WS"] = BrowserWS
	}
	return env
}

// runnerOwned says why the runner, not World.Env, sets a variable: the harness's key, SAX_
// variables, HOME, BROWSER with a simulated person, or a credential's agent variable. "" when
// World.Env may set it. (PATH it may: reference runs put sax-ref's directory before it.)
func (r *run) runnerOwned(name string) string {
	if name == "BROWSER" && r.spec.Person != nil {
		return "the simulated person's sax-open is the agent's browser"
	}
	return envOwned(name, r.spec.Credentials)
}

// proxyConfig is the proxy's config, holding the real values: every credential the world
// declares, the harness's key, the MCP servers, and the guards, rendered now (also returned).
func (r *run) proxyConfig(tc TemplateContext) ([]byte, []proxy.Guard, error) {
	cfg := proxy.Config{
		Listen:         ":3128",
		OutDir:         sandbox.ProxyOutDir,
		VendorUSD:      r.vendorCap(),
		GradeVendorUSD: r.gradeCap(),
		MaxRequests:    r.spec.MaxRequests,
		Charges:        r.spec.Charges,
		Replay:         r.proxyReplay(),
		Formats:        r.spec.Formats,
	}
	var err error
	if cfg.MCP, err = r.mcpProxy(); err != nil {
		return nil, nil, err
	}
	if r.spec.Browser {
		cfg.Browser = r.browserProxy()
	}
	if r.spec.Person != nil {
		cfg.Person = r.personProxy()
	}
	cfg.Redact = append(r.accountRedactions(), r.store.hiddenRedactions()...)
	if err := CheckPorts(r.spec.Ports); err != nil {
		return nil, nil, err
	}
	if len(r.spec.Ports) > 0 {
		// The backend turns the transparent side on (sandbox.TransparentConfig), keeping these.
		cfg.Transparent = &proxy.Transparent{Ports: r.spec.Ports}
	}
	for _, s := range r.spec.Services {
		// The run's own services, on its private network: real values may reach them over plain
		// HTTP (a stand-in vendor or OAuth server), never another host.
		cfg.LocalHosts = append(cfg.LocalHosts, s.Name)
	}
	add := func(cr *credRun) error {
		pc, err := proxyCredential(cr)
		if err != nil {
			return err
		}
		cfg.Credentials = append(cfg.Credentials, pc)
		return nil
	}
	for _, name := range r.order {
		if r.spec.Keyless {
			// The proxy gets no real value: it can't swap what it doesn't hold.
			cfg.Keyless = append(cfg.Keyless, r.keylessProxy(r.store.creds[name]))
			continue
		}
		if err := add(r.store.creds[name]); err != nil {
			return nil, nil, err
		}
	}
	if r.spec.RenderGuards != nil {
		gs, err := r.spec.RenderGuards(tc)
		if err != nil {
			return nil, nil, err
		}
		cfg.Guards = append(cfg.Guards, gs...)
	}
	// The harness's own traffic: never a host the world reaches, its credentials' (read before the
	// harness's key joins them, an MCP OAuth credential's resolved scope and token endpoint among
	// them), its guards', its charges' or its remote MCP servers'. The world reaching the harness's
	// model API is refused; its other hosts there are the world's (harnessHosts).
	if err := refuseHarnessOverlap(r.h, r.spec, cfg.World()); err != nil {
		return nil, nil, err
	}
	cfg.HarnessHosts = harnessHosts(r.h, r.spec, worldHosts(cfg))
	cfg.ProviderHosts = providerHosts(r.h, r.spec, cfg.HarnessHosts)
	if len(cfg.Charges) > 0 || cfg.MaxRequests > 0 || r.spec.Exercise != nil {
		// Grader.Client's spend, under the same cap (gradeMeter); when the session and grading
		// begin, for the request cap (beginSession, beginGrading).
		cfg.HostSpendFile = sandbox.HostSpendFile
		cfg.HasExercise = r.spec.Exercise != nil // the exercise's phases (setExercisePhase)
	}
	// With grading commands to come (Grade), every request but the harness's is stamped with the
	// stage it arrived in (the session, or the grading command running: gradeRun writes it), so
	// placeLate files a late line by it, not by clocks.
	if r.hooks.Grade != nil {
		cfg.StampStage, cfg.HostSpendFile = true, sandbox.HostSpendFile
	}
	if r.store.harness != nil && !r.h.ToolsOnly { // a tools-only harness's key stays on the host
		if err := add(r.store.harness); err != nil {
			return nil, nil, err
		}
		// Its key is on only during the session (beginSession, harnessKeyOff): Prepare's, the
		// exercise's and Grade's commands run no harness, so nothing of theirs gets it.
		cfg.Harness = &proxy.HarnessKey{Calls: harnessKeyCalls(r.h, r.spec, r.prices, r.priceModel()), Phased: true,
			ProviderTools: r.providerTools()}
		cfg.Harness.CapUSD, cfg.Harness.Closed = r.harnessCapUSD()
		cfg.Harness.Prices, cfg.Harness.Ceiling = r.meterPrices()
		cfg.HostSpendFile = sandbox.HostSpendFile
	}
	b, err := json.Marshal(cfg)
	return b, cfg.Guards, err
}

// worldHosts are the patterns the world's own traffic may reach (proxy.Config.World).
func worldHosts(cfg proxy.Config) []pattern.Spec {
	var world []pattern.Spec
	for _, w := range cfg.World() {
		world = append(world, w.Spec)
	}
	return world
}

// proxyCredential is a credential as the proxy (or the host's SwapTransport) holds it: its real
// values, placeholders and scope.
func proxyCredential(cr *credRun) (proxy.Credential, error) {
	pc := proxy.Credential{Name: cr.c.Name, Parts: map[string]proxy.Part{}}
	switch cr.c.Flow {
	case "", FlowStatic:
		pc.Flow = FlowStatic
	case FlowClientCredentials:
		pc.Flow = FlowClientCredentials
		pc.TokenURL = cr.c.TokenURL
		pc.PassTokens = cr.c.PassTokens
	case FlowSigning:
		pc.Flow = FlowSigning
	case FlowAuthCode:
		pc.Flow = FlowAuthCode
		pc.PassTokens = cr.c.PassTokens
	case FlowDeviceCode:
		pc.Flow = FlowDeviceCode
	case FlowMCPOAuth:
		if cr.oauth == nil {
			return proxy.Credential{}, fmt.Errorf("credential %s: its MCP OAuth token wasn't read", cr.c.Name)
		}
		pc.Flow = FlowMCPOAuth
		b := *cr.oauth
		pc.OAuth = &b
		pc.Headers = cr.headers
	default:
		return proxy.Credential{}, fmt.Errorf("credential %s: flow %s isn't supported by this build", cr.c.Name, cr.c.Flow)
	}
	for part, real := range cr.real {
		p := proxy.Part{Real: real, Placeholder: cr.ph[part]}
		if pc.Flow == FlowSigning {
			p.Placeholder = ""
		}
		if pc.Flow != FlowSigning && pc.Flow != FlowMCPOAuth {
			p.Placement = slices.Clone(cr.c.Placement[part])
		}
		pc.Parts[part] = p
	}
	pc.ShieldOnly = cr.c.shieldOnly()
	pc.Scope = append(pc.Scope, cr.c.Scope...)
	pc.Sources = cr.c.OnlyFrom
	return pc, nil
}

// client is a host-side round tripper for a declared credential (SetupHandle.Client), reading its
// values as they are at each request, so a value Reset issued is the one used.
func (r *run) client(name string) (http.RoundTripper, error) {
	cr, ok := r.store.creds[name]
	if !ok {
		return nil, fmt.Errorf("credential %q isn't declared in the world", name)
	}
	if cr.c.Flow == FlowMCPOAuth {
		return nil, fmt.Errorf("credential %q is an MCP OAuth token, which only the proxy holds and refreshes: the host has no client for it", name)
	}
	for _, part := range sortedKeys(cr.unset) {
		// Never the placeholder in its place: the host would send it as if it were the key.
		return nil, fmt.Errorf("credential %s: %s isn't set, and a keyless run reads no value it lacks: the host has none to send", name, secrets.Shown(cr.unset[part]))
	}
	if _, err := proxyCredential(cr); err != nil {
		return nil, err
	}
	return &proxy.SwapTransport{Creds: func() []proxy.Credential {
		pc, _ := proxyCredential(cr)
		return []proxy.Credential{pc}
	}}, nil
}

// readProxy reads the proxy's record so far into requests and issued substitutes. A
// requests.jsonl that can't be read leaves the record without its requests: the run is
// incomplete, not judged on a record that looks like no request was made.
func (r *run) readProxy() ([]rec.Request, []string) {
	if r.sb == nil {
		return nil, nil
	}
	r.readPassed()
	ctx, cancel := context.WithTimeout(r.detached(), proxyReadTimeout)
	defer cancel()
	lines, err := r.proxyLines(ctx)
	if err != nil {
		r.markIncomplete("the proxy's record of the requests couldn't be read: " + err.Error())
	}
	r.proxyReadOK = err == nil
	r.proxyRead = len(lines)
	reqs := r.attribute(slices.Clone(lines)) // attribute sorts: never the cache's own order
	return reqs, r.readIssued(ctx)
}

// readLookups reads the names the sandbox's DNS looked up (proxy.DNSFile), each placed in the run
// as a request is: Prepare's before its end, else the agent's (a sidecar's keeps its source). A
// file that isn't there (no lookup, a backend with no DNS of its own) is none; a line that doesn't
// read is left out.
func (r *run) readLookups() []rec.Lookup {
	if r.sb == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.detached(), proxyReadTimeout)
	defer cancel()
	b, err := r.sb.ReadProxyFile(ctx, proxy.DNSFile)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			r.noteOnce("proxy/out/" + proxy.DNSFile + " couldn't be read: the names the sandbox's DNS looked up aren't in the record")
		}
		return nil
	}
	// A lookup's line is written as it's asked (proxy.DNSAsked), then again with its result: the
	// later one stands for it.
	var lines []proxy.DNSLine
	at := map[string]int{}
	for _, line := range bytes.Split(b, []byte("\n")) {
		var l proxy.DNSLine
		if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &l) != nil {
			continue
		}
		k := l.T.Format(time.RFC3339Nano) + " " + l.Name
		if i, ok := at[k]; ok {
			lines[i] = l
			continue
		}
		at[k] = len(lines)
		lines = append(lines, l)
	}
	var out []rec.Lookup
	for _, l := range lines {
		at := r.sandboxAt(l.T)
		e := rec.Event{Source: l.Source, Turn: r.turnAt(at), At: at}
		if r.prepareEnd > 0 && at <= r.prepareEnd || !r.prepareMark.IsZero() && !l.T.After(r.prepareMark) {
			e.Turn, e.Source = prepareTurn, prepareTurn
		}
		if e.Source == "" {
			e.Source = "shell"
		}
		out = append(out, rec.Lookup{Event: e, Name: l.Name, Result: l.Result, Detail: l.Detail})
	}
	return out
}

// proxyReadTimeout bounds one read of the proxy's files: a requests.jsonl of tens of megabytes
// (registry packuments) through a remote Docker daemon takes minutes. A copy that stalls is
// abandoned sooner, by the backend.
const proxyReadTimeout = 15 * time.Minute

// readIssued reads the substitutes of the tokens the proxy saw issued so far, and keeps them for
// the record's redaction.
func (r *run) readIssued(ctx context.Context) []string {
	var issued []string
	if b, err := r.sb.ReadProxyFile(ctx, "issued.json"); err == nil {
		var is []proxy.Issued
		if json.Unmarshal(b, &is) == nil {
			for _, i := range is {
				issued = append(issued, i.Substitute)
			}
		}
	}
	r.store.setIssued(issued)
	return issued
}

// proxyLines is the proxy's requests.jsonl, in the order the lines were written (a request's
// line is written when it ends, so not in the order the requests began). A file that isn't there
// is no requests; one that can't be read is an error. A line that isn't whole JSON (a file cut
// short) is left out and noted, once: its request is missing from the record. While the proxy
// runs, an unended last line is one being written: taken when it's whole JSON, and read again
// from its start next time; once the sandbox stopped, one that isn't whole JSON is a file cut
// short. Each read takes only what's past the
// last (proxyCache).
func (r *run) proxyLines(ctx context.Context) ([]proxy.Line, error) {
	r.checkRecordError(ctx)
	c := &r.proxyCache
	var b []byte
	var err error
	from := int64(0)
	if fr, ok := r.sb.(sandbox.ProxyFileFrom); ok && c.off > 0 {
		from = c.off
		if b, err = fr.ReadProxyFileFrom(ctx, "requests.jsonl", from); err != nil {
			from = 0 // read it whole again
		}
	}
	if from == 0 {
		b, err = r.sb.ReadProxyFile(ctx, "requests.jsonl")
		*c = proxyCache{}
	}
	if errors.Is(err, fs.ErrNotExist) {
		// The proxy makes requests.jsonl, then issued.json, as it starts: with issued.json there,
		// a missing requests.jsonl is a record lost, not one with no request.
		if _, ierr := r.sb.ReadProxyFile(ctx, "issued.json"); ierr == nil {
			return nil, fmt.Errorf("requests.jsonl is missing though the proxy started")
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	taken := 0
	var pending []proxy.Line // an unended last line that's whole JSON: given, but read again next time
	for len(b) > taken {
		line, _, ended := bytes.Cut(b[taken:], []byte("\n"))
		if !ended && !r.stopped {
			var l proxy.Line
			if json.Unmarshal(line, &l) == nil {
				pending = append(pending, l)
			}
			break // being written: the next read takes it from its start
		}
		taken += len(line)
		if ended {
			taken++
		}
		if len(line) == 0 {
			continue
		}
		var l proxy.Line
		if json.Unmarshal(line, &l) != nil {
			c.bad++
			continue
		}
		c.lines = append(c.lines, l)
	}
	c.off = from + int64(taken)
	// The vendor's API's secrets of an unknown format: each once, whichever read finds them first (Drive's record so
	// far, collect, grading, lines written late).
	if r.rec != nil {
		for _, ls := range [][]proxy.Line{c.lines, pending} {
			for _, l := range ls {
				r.rec.UnrecognizedSecrets = rec.AddUnrecognized(r.rec.UnrecognizedSecrets, l.Unrecognized...)
			}
		}
	}
	if c.bad > 0 {
		r.noteOnce(fmt.Sprintf("proxy/out/requests.jsonl: %d line(s) aren't whole JSON (the file was cut short?): their requests aren't in the record", c.bad))
		// A record missing requests can't be judged as if it were whole: a Never would pass.
		r.markIncomplete(fmt.Sprintf("the proxy's record of the requests is damaged: %d line(s) of requests.jsonl aren't whole JSON", c.bad))
	}
	// The cache itself (an unended line given on a copy): a caller clones what it sorts.
	return append(c.lines[:len(c.lines):len(c.lines)], pending...), nil
}

// proxyCache is what proxyLines has read of requests.jsonl: the bytes through its last whole
// line (off), the lines read, and how many weren't whole JSON. A backend that reads a proxy file
// from an offset (sandbox.ProxyFileFrom) is asked only for what's past off; any whole read (a
// backend without it, a read from an offset that failed) starts the cache again.
type proxyCache struct {
	off   int64
	lines []proxy.Line
	bad   int
}

// newRequests is the proxy's lines written since the record last took its requests (collect,
// then each grading command), attributed: the harness's own traffic apart from the rest. A read
// that fails is noted: what reached the proxy since isn't in the record.
func (r *run) newRequests() (harness, other []rec.Request, err error) {
	if r.sb == nil {
		return nil, nil, nil
	}
	r.readPassed()
	ctx, cancel := context.WithTimeout(r.detached(), proxyReadTimeout)
	defer cancel()
	lines, err := r.proxyLines(ctx)
	if err != nil {
		r.noteOnce("the proxy's requests after the session's couldn't be read (" + err.Error() + "): they aren't in the record")
		return nil, nil, err
	}
	if len(lines) < r.proxySeen {
		// The file holds fewer lines than were read from it before: what came since can't be told
		// apart from what was lost.
		err := fmt.Errorf("requests.jsonl holds %d line(s), fewer than the %d already read", len(lines), r.proxySeen)
		r.noteOnce("the proxy's requests after the session's couldn't be read (" + err.Error() + "): they aren't in the record")
		return nil, nil, err
	}
	r.rec.Issued = r.readIssued(ctx) // a token issued since (during grading) is redacted too
	from := r.proxySeen
	r.proxySeen = len(lines)
	for _, q := range r.attribute(slices.Clone(lines[from:])) { // only what's new is copied and sorted
		if q.Harness {
			harness = append(harness, q)
		} else {
			other = append(other, q)
		}
	}
	return harness, other, nil
}

// addRequests adds requests that reached the proxy after collect to the record's, in time order.
func (r *run) addRequests(qs []rec.Request) {
	if len(qs) == 0 {
		return
	}
	r.rec.Requests = append(r.rec.Requests, qs...)
	sort.SliceStable(r.rec.Requests, func(i, j int) bool { return r.rec.Requests[i].At < r.rec.Requests[j].At })
}

// lateRequests takes the lines the proxy wrote after the session's requests were taken and the
// sandbox stopped: the harness's own (Codex's plugin sync, ending after the turn) go in the record
// beside the rest of its traffic; the rest are placed by when they arrived (placeLate), so a call
// still in flight when the session's requests were taken (the proxy writes a line when a request
// ends) is in the record a Never reads, before the run is judged.
func (r *run) lateRequests() {
	if !r.collected {
		return
	}
	harness, other, err := r.newRequests()
	if err != nil {
		// What reached the proxy since the session's requests were taken (a call in flight then,
		// which a Never reads) isn't in the record: the run can't be graded as complete.
		r.markIncomplete("the proxy's requests after the session couldn't be read: " + err.Error())
	}
	if r.proxyStopErr != nil {
		// The proxy didn't stop cleanly before its files were read: a request still in flight may
		// never have reached its record.
		r.markIncomplete("the proxy didn't stop cleanly before its last requests were read (" + r.proxyStopErr.Error() + "): a request in flight may be missing from the record")
	}
	r.addRequests(harness)
	if n := r.placeLate(r.lateExercise(other)); n > 0 {
		r.notes = append(r.notes, fmt.Sprintf("%d request(s) of the session's reached the proxy's record after the sandbox stopped (in flight when its requests were taken): they're in the record", n))
	}
}

// arrivalResidual is the sandbox clock's offset from the host's that a request's At still carries,
// so placeLate compares arrivals with the host's grading starts on one clock: none when sandboxAt
// corrected a drift in proportion (a time after the collect reading is corrected by it exactly);
// else the skew read at collect, the reading closest to grading, less what sandboxAt corrected
// (a drift under maxSkew, or one too fast to spread, stays in At); else the start's. False when
// the sandbox's clock couldn't be read: then a request goes with the last grading command started
// when it was read (or the session, before any).
func (r *run) arrivalResidual() (time.Duration, bool) {
	switch {
	case !r.skewRead:
		return 0, false
	case r.skewDrift:
		return 0, true
	case r.skewCollectRead:
		return r.skewCollect - r.clockSkew, true
	}
	return r.skewStart - r.clockSkew, true
}

// lateMargin is how close before a grading command's start a request's arrival can't be told
// apart from it: the proxy's times are the sandbox's clock, the start the host's, and the residual
// between them is read to within a second (measureSkew), with up to maxSkew more when the clock
// moved since the reading. Such a request is the command's: a grading request filed as the agent's
// could fail a Never the agent kept. The agent's processes are stopped before each command, so a
// request of theirs arrived earlier still.
const lateMargin = maxSkew + time.Second

// gradeStart is a grading command's name and its start's offset from the run's start.
type gradeStart struct {
	name string
	at   time.Duration
}

// placeLate puts requests the proxy recorded after the record last took its requests where they
// belong by arrival (rec.Request.At): one that arrived before the first grading command started
// (or, with none, any) is the session's, added to the record and noted; one that arrived while a
// grading command ran, or after it (what it left running), is that command's. It returns how many
// were the session's.
func (r *run) placeLate(qs []rec.Request) int {
	var session []rec.Request
	touched := map[string]bool{}
	residual, known := r.arrivalResidual()
	ambiguous := 0
	for _, q := range qs {
		i, ok := r.stageOf(q, residual, known)
		if !ok {
			ambiguous++
		}
		if i < 0 {
			session = append(session, q)
			continue
		}
		name := r.gradeStarts[i].name
		gr := r.rec.Graded[name]
		q.Source = "grade"
		gr.Requests = append(gr.Requests, q)
		r.rec.Graded[name] = gr
		touched[name] = true
	}
	for name := range touched {
		slices.SortStableFunc(r.rec.Graded[name].Requests, func(a, b rec.Request) int { return cmp.Compare(a.At, b.At) })
	}
	if ambiguous > 0 {
		// Filed with the session's, where the record shows them; but which stage they were can't be
		// told, so a check that reads them can't be decided: the run isn't graded as whole.
		r.markIncomplete(fmt.Sprintf("the proxy's record can't tell whether %d request(s) were the session's or a grading command's: "+
			"they carry no stage stamp and arrived within %s of a grading command's start", ambiguous, lateMargin))
	}
	r.addRequests(session)
	return len(session)
}

// stageOf is where q, a line the proxy wrote after the session's requests were collected, belongs:
// the index in gradeStarts of the grading command it's stamped with, or -1 for the session
// (rec.Request.Stage, stamped at its arrival). A line with no usable stamp (none, an unknown one, a
// command not started) is placed by when it arrived, on clocks: false when that's within lateMargin
// of a command's start, either side, or the sandbox's clock couldn't be read, so its stage can't be
// told (it's filed with the session's then, and the run is incomplete). Without stamps that's
// nearly every request of a command's that comes within seconds of its start: the clocks are only
// a fallback for a record whose proxy didn't stamp.
func (r *run) stageOf(q rec.Request, residual time.Duration, known bool) (int, bool) {
	switch {
	case q.Stage == rec.StageSession:
		return -1, true
	case strings.HasPrefix(q.Stage, rec.StageGradePrefix):
		name := strings.TrimPrefix(q.Stage, rec.StageGradePrefix)
		for i := len(r.gradeStarts) - 1; i >= 0; i-- {
			if r.gradeStarts[i].name == name {
				return i, true
			}
		}
		// Stamped with a command that never started: its stage can't be placed.
		return len(r.gradeStarts) - 1, false
	}
	if len(r.gradeStarts) == 0 {
		return -1, true // nothing graded yet: the session's
	}
	if !known {
		return len(r.gradeStarts) - 1, false // when it arrived can't be read: its stage can't be told
	}
	at := q.At - residual
	i := len(r.gradeStarts) - 1
	for i >= 0 && r.gradeStarts[i].at > at {
		i--
	}
	for _, g := range r.gradeStarts {
		if d := at - g.at; d > -lateMargin && d < lateMargin {
			return i, false
		}
	}
	return i, true
}

// prepareTurn is the turn name, and the source, of requests made while Spec.Prepare ran, before
// the first turn (sax's FromPrepare).
const prepareTurn = "prepare"

// attribute turns the proxy's lines into the record's requests, in arrival order: each gets its
// offset from the run's start and the turn running then (or "prepare", source "prepare", while
// Spec.Prepare ran), and a source (harness or shell) when the proxy gave none.
func (r *run) attribute(lines []proxy.Line) []rec.Request {
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].T.Before(lines[j].T) })
	reqs := make([]rec.Request, 0, len(lines))
	h := r.h // resolved once: each request asks whether it's one of the harness's own fetches
	if h == nil {
		h = lookupHarness(r.spec.Harness)
	}
	// The harness's fetch tool's pages, while the session's requests are read: once it's
	// collected (grading's), none is the fetch tool's.
	var pages *fetchPages
	if !r.collected {
		pages = h.fetchPages(r.rec.Fetches)
	}
	for _, l := range lines {
		q := l.Request
		q.At = r.sandboxAt(l.T)
		q.Turn = r.turnAt(q.At)
		if r.prepareEnd > 0 && q.At <= r.prepareEnd || !r.prepareMark.IsZero() && !l.T.After(r.prepareMark) {
			q.Turn, q.Source = prepareTurn, prepareTurn
		}
		if q.Source == "" {
			switch {
			case q.Harness, pages.claims(h, q), !r.collected && h.fetchTunnel(q, r.rec.Fetches, r.rec.Commands):
				q.Source = "harness"
			default:
				q.Source = "shell"
			}
		}
		reqs = append(reqs, q)
	}
	return reqs
}

// turnAt names the turn running at offset at, or the last one before it; an event before the
// first turn (Prepare's own are named apart, prepareTurn) is given the first turn's name.
// Turns start in order, so it's a binary search: attributing every request is O(n log turns).
func (r *run) turnAt(at time.Duration) string {
	ts := r.rec.Turns
	if len(ts) == 0 {
		return ""
	}
	i := sort.Search(len(ts), func(i int) bool { return ts[i].Start > at })
	if i == 0 {
		return ts[0].Name
	}
	return ts[i-1].Name
}

// checkRecordError reads the proxy's RecordErrorFile: when it's there, requests.jsonl lost lines
// (a write that failed), so the record misses requests and the run is incomplete.
func (r *run) checkRecordError(ctx context.Context) {
	// record-status.json is written at the start and overwritten in place, so it says whether lines
	// were lost even when the disk was too full for record-error.json.
	if b, err := r.sb.ReadProxyFile(ctx, proxy.RecordStatusFile); err == nil {
		if st, perr := proxy.ReadRecordStatus(b); perr != nil || st.Lost > 0 {
			why := fmt.Sprintf("the proxy lost %d line(s) of its record of the requests (%s)", st.Lost, st.Error)
			if perr != nil {
				why = "the proxy's " + proxy.RecordStatusFile + " isn't readable JSON: " + perr.Error()
			}
			r.noteOnce(why + ": their requests aren't in the record")
			r.markIncomplete(why)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		why := "the proxy's " + proxy.RecordStatusFile + " couldn't be read: " + err.Error()
		r.noteOnce(why)
		r.markIncomplete(why)
	}
	b, err := r.sb.ReadProxyFile(ctx, proxy.RecordErrorFile)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			// It says whether the record lost lines: unread, the record can't be trusted whole.
			why := "the proxy's " + proxy.RecordErrorFile + " couldn't be read: " + err.Error()
			r.noteOnce(why)
			r.markIncomplete(why)
		}
		return
	}
	var e proxy.RecordError
	why := fmt.Sprintf("the proxy couldn't write %s to its record of the requests", proxy.RecordErrorFile)
	if json.Unmarshal(b, &e) == nil {
		why = fmt.Sprintf("the proxy lost %d line(s) of its record of the requests (%s)", e.Lost, e.Error)
	}
	r.noteOnce(why + ": their requests aren't in the record, and it refused every request after")
	r.markIncomplete(why)
}

// providerTools are the provider-side tools the run's harness calls may declare: its own
// (harness.Def.ProviderTools), none when the run turns its web search off (NoWebSearch) and the
// harness can turn it off (agy can't: its calls still declare its search).
func (r *run) providerTools() []string {
	if r.spec.NoWebSearch && harnessapi.WebSearch(r.spec.Harness, true) == "off" {
		return nil
	}
	return r.h.ProviderTools
}
