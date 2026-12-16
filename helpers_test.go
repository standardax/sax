package sax

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/inbox/mailtrap"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/llm/jev"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/secrets/gcpsm"
	"github.com/standardax/sax/internal/secrets/onepassword"
)

// The command is internal/cli; these
// tests still drive it with sax's authoring types, by the names they used.
type (
	runOptions    = cli.RunOptions
	judgeOptions  = cli.JudgeOptions
	judgeChoice   = cli.JudgeChoice
	fixArgs       = cli.FixArgs
	pickOptions   = cli.PickOptions
	candidateArgs = cli.CandidateArgs
	costFlags     = cli.CostFlags
	mcpAuthDeps   = cli.McpAuthDeps
	stringList    = cli.StringList
)

var (
	runSuiteCase      = cli.RunSuiteCase
	judgeRun          = cli.JudgeRun
	accept            = cli.Accept
	resolveJudge      = cli.ResolveJudge
	pagesURLs         = cli.PagesURLs
	exitCode          = cli.ExitCode
	validateLiveV     = cli.ValidateLiveV
	runFix            = cli.RunFix
	withCandidates    = cli.WithCandidates
	runPicks          = cli.RunPicks
	mcpAuthMain       = cli.McpAuthMain
	validateHarnesses = cli.ValidateHarnesses
	outRef            = cli.OutRef
	fixShims          = cli.FixShims
	resolveInbox      = cli.ResolveInbox
	pickAgent         = cli.PickAgent
	measured          = cli.Measured
	textProviders     = cli.TextProviders
	reclassifyPicks   = cli.ReclassifyPicks
	fixSkills         = cli.FixSkills
	fixRuns           = cli.FixRuns
	caseRuns          = cli.CaseRuns
	candidateFiles    = cli.CandidateFiles
	terminals         = cli.Terminals
	sweepStale        = cli.SweepStale
	measuredIn        = cli.MeasuredIn
	lockNotes         = cli.LockNotes
	judgeSpend        = cli.JudgeSpend
	interruptible     = cli.Interruptible
	failedRequests    = cli.FailedRequests
	explicitN         = cli.ExplicitN
	credName          = cli.CredName
	checkStore        = cli.CheckStore
	caseRev           = cli.CaseRev
)

// ManifestOptions and Manifest are saxtest's (a test of package sax can't import saxtest): the
// manifest of the cases (all when nil), as saxtest.Manifest and the manifest command print it.
type ManifestOptions = manifest.Options

func Manifest(w io.Writer, s *Suite, cases []Case, o ManifestOptions) error {
	return manifest.Render(w, buildManifest(s, cases, o), o)
}

// linkOnePassword links the 1Password integration for one test, as a suite's blank import does:
// the root test binary links none (it is TestCLIGolden's child too).
func linkOnePassword(t *testing.T) {
	t.Helper()
	if secrets.Registered("op") {
		return
	}
	onepassword.Register()
	t.Cleanup(func() { secrets.UnregisterScheme("op") })
}

// linkGCPSM links the gcp integration's Secret Manager source for one test, as a suite's blank
// import does.
func linkGCPSM(t *testing.T) {
	t.Helper()
	if secrets.Registered("gcpsm") {
		return
	}
	gcpsm.Register()
	t.Cleanup(func() { secrets.UnregisterScheme("gcpsm") })
}

// linkJev links the jev integration's judge for one test, as a suite's blank import does.
func linkJev(t *testing.T) {
	t.Helper()
	if llm.Registered(llm.Jev) {
		return
	}
	jev.Register()
	t.Cleanup(func() { llm.Unregister(llm.Jev) })
}

// linkMailtrap links the mailtrap integration's inbox provider for one test, as a suite's blank
// import does.
func linkMailtrap(t *testing.T) {
	t.Helper()
	if inbox.Registered("mailtrap") {
		return
	}
	mailtrap.Register()
	t.Cleanup(func() { inbox.Unregister("mailtrap") })
}

// A launcher that runs the real proxy in this process, with the config the run rendered, in
// place of Docker: each turn's agent is a Go function making requests through it, and the run
// reads the proxy's record as it would a sandbox's. Upstream hosts are served by upstream (TLS).

// agentFunc plays one turn: it makes requests with client, which goes through the run's proxy.
type agentFunc func(turn string, client *http.Client) string

type proxySess struct {
	client *http.Client
	play   agentFunc
}

func (s proxySess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: s.play(name, s.client)}, nil
}

// proxyInstance is the stand-in sandbox: it reads the proxy's files and stops it.
type proxyInstance struct {
	sandboxtest.Fake
	p    *proxy.Proxy
	out  string
	addr string // where the proxy listens, host:port
	// hostFile is the proxy's host spend file, written by WriteHostSpend, under a request cap
	// ("" drops what's written, as sandboxtest.Fake does).
	hostFile string
}

func (i *proxyInstance) WriteHostSpend(_ context.Context, b []byte) error {
	if i.hostFile == "" {
		return nil
	}
	return os.WriteFile(i.hostFile, b, 0o600)
}

func (i *proxyInstance) Exec(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, errors.New("no agent container in this test")
}
func (i *proxyInstance) CopyIn(context.Context, string, string) error {
	return errors.New("no container")
}
func (i *proxyInstance) CopyOut(context.Context, string, string) error {
	return fs.ErrNotExist // no agent container: nothing to copy (a failed copy would make the run incomplete)
}
func (i *proxyInstance) CopyOutOmitting(context.Context, string, string, func(string) bool) error {
	return fs.ErrNotExist
}
func (i *proxyInstance) ReadProxyFile(_ context.Context, name string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(i.out, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return b, err
}
func (i *proxyInstance) Stop(ctx context.Context) error {
	return i.p.Shutdown(ctx)
}

// proxyLauncher starts the run's proxy in process; launches records each launch's config.
func proxyLauncher(t *testing.T, upstream http.Handler, play agentFunc, configs *[]proxy.Config) *runner.Launcher {
	t.Helper()
	srv := httptest.NewTLSServer(upstream)
	t.Cleanup(srv.Close)
	return &runner.Launcher{Start: func(ctx context.Context, l runner.Launch) (runner.Started, error) {
		var cfg proxy.Config
		if err := json.Unmarshal(l.ProxyConfig, &cfg); err != nil {
			return runner.Started{}, err
		}
		if configs != nil {
			*configs = append(*configs, cfg)
		}
		out := t.TempDir()
		cfg.OutDir, cfg.Listen = out, "127.0.0.1:0"
		hostFile := ""
		if cfg.MaxRequests > 0 && cfg.HostSpendFile != "" {
			// The request cap reads when the session and grading begin from the host's file.
			hostFile = filepath.Join(t.TempDir(), "host-spend.json")
			cfg.HostSpendFile = hostFile
		}
		p, err := proxy.New(cfg)
		if err != nil {
			return runner.Started{}, err
		}
		p.Logf = t.Logf
		p.LookupHost = func(context.Context, string) ([]string, error) { return []string{"93.184.215.14"}, nil } // public: the dial filter checks it
		p.Transport = &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
			},
			TLSClientConfig:    &tls.Config{InsecureSkipVerify: true},
			DisableCompression: true,
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return runner.Started{}, err
		}
		go p.Serve(ln)
		var ca []byte
		for i := 0; i < 300; i++ {
			if ca, err = os.ReadFile(filepath.Join(out, "ca.pem")); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(ca) {
			return runner.Started{}, fmt.Errorf("the proxy's CA never appeared")
		}
		pu, _ := url.Parse("http://" + ln.Addr().String())
		client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu), TLSClientConfig: &tls.Config{RootCAs: pool}}}
		return runner.Started{Session: proxySess{client: client, play: play}, Instance: &proxyInstance{p: p, out: out, addr: ln.Addr().String(), hostFile: hostFile}}, nil
	}}
}
