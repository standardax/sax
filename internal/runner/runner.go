// Package runner runs one case end to end: the run's whole envelope, from its credentials to the
// redacted record.json and verdict.json. sax gives it plain data (Spec) and the case's functions
// (Hooks); it never imports sax.
//
// A run, under one deferred teardown and the case's Exclusive locks:
//
//	credentials → sidecars (services, inboxes, the browser) and inboxes → Reset → session (Drive)
//	→ collect (services' snapshots) → the exercise (exercise.go), with its verify reads → Grade → stop → post-session notes → Cleanup → services'
//	logs → the process trace → Judge → snapshot redaction → redacted record.json and verdict.json → sidecars removed
//	→ unlock
//
// However it ends (an error, a panic in Cleanup or Judge, a canceled context), the sandbox, the
// sidecars, the proxy's config and its list of passed tokens are removed, the snapshots are redacted and the
// locks released. An interrupted run still runs Cleanup and the notes, skips Judge, and writes
// its redacted files before returning the interrupt. Once Reset has been called, Cleanup runs
// even when Reset fails or the run is interrupted before its session: it then sees a record with
// no session.
package runner

import (
	"context"
	"errors"
	"fmt"
	"github.com/standardax/sax/internal/runfiles"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/standardax/sax/internal/detect"
	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/lock"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/standin"
	"github.com/standardax/sax/internal/verdict"
)

// Spec is one run of one case, as plain data.
type Spec struct {
	CaseID    string
	RunDir    string // an absolute path; created, owner-only
	SuiteDir  string // paths in the case are relative to it
	WordingID string // recorded

	SuiteRev *rec.SuiteRev // recorded: the suite's revision

	Harness string // a registered agent: "claude-code", "codex"
	Model   string
	// NoWebSearch turns the harness's own web search off, where it can be (harness.WebSearch says).
	NoWebSearch bool
	Image       string // "" for the harness's built-in image
	KeyEnv      string // the variable holding the harness's real key
	// ProviderURL is the base URL of an OpenAI- or Anthropic-compatible model API, for an
	// openai-compatible/ or anthropic-compatible/ model on OpenCode or Pi (CheckProviderURL).
	ProviderURL string

	Credentials []CredentialSpec // in declaration order
	// Formats are the suite's registered secret formats and not_secrets (Product.SecretFormats,
	// NotSecrets): with the built-in formats, kept out of everything the run keeps (the proxy's
	// record included), never out of what the agent gets.
	Formats detect.Config
	// Inboxes are World.Inboxes' names, made by the provider InboxProvider names (internal/inbox;
	// "" for mailpit) before Reset.
	Inboxes       []string
	InboxProvider string
	// Registries are the package registries checked through the proxy before the first turn
	// (preflight.go): names in Registries, http(s) URLs, or NoRegistries alone. Empty: npm when the
	// image has npm, PyPI when it has pip.
	Registries []string
	// Ports are World.Ports: the proxy's transparent side listens on them too (CheckPorts).
	Ports []int
	// Browser runs a headless Chromium in a sidecar (browser.go), reached at SAX_BROWSER_WS.
	Browser bool
	// Services are World.Services, sidecars in the run's group (services.go); SetupFiles a
	// directory (relative to SuiteDir) at /setup for Prepare only (setupfiles.go).
	Services   []ServiceSpec
	SetupFiles string
	// Person is World.Person (person.go): its own browser sidecar, detection during each turn, the
	// callback replayed in the agent's container.
	Person *PersonSpec
	// RenderGuards gives the guards, evaluated when the sandbox starts.
	RenderGuards func(TemplateContext) ([]proxy.Guard, error)
	// RenderEnv renders World.Env, for the sandbox and offline Exec.
	RenderEnv func(TemplateContext) (map[string]string, error)

	// Limits: the run's time (Drive and Grade), turns (Ask turns don't count) and spend; 0 for none.
	Timeout time.Duration
	Turns   int
	USD     float64
	// VendorUSD caps the run's spend on the product (0: no cap), counted by the proxy from
	// Charges (and on the host for Grader.Client); the run notes what was counted and records it
	// as rec.Record.VendorUSD.
	VendorUSD float64
	Charges   []proxy.Charge
	// GradeVendorUSD, above 0, is grading's own cap (Grade's commands and Grader.Client), apart
	// from VendorUSD, which then caps the agent's spend alone; grading's part is recorded as
	// rec.Record.GradeVendorUSD. 0: grading shares VendorUSD.
	GradeVendorUSD float64
	// MaxRequests caps the agent's requests that carry one of the run's credentials (0: none),
	// counted by the proxy from the session's start until grading's (proxy.Config.MaxRequests);
	// recorded as rec.Record.RequestCap.
	MaxRequests int
	// Exercise, when set, is tried after the session (exercise.go): the app the agent left is
	// started and sent what a user would, after every process of the agent's is stopped.
	Exercise *ExerciseSpec
	// VendorLeft, when VendorLeftSet, is what's left of the cross-run vendor budgets for this
	// run (a case's CaseVendorUSD, the suite's VendorBudget, as measure's ledger counts them): a
	// further cap on its vendor spend, and a refusal at it stops the run ("vendor budget").
	VendorLeft    float64
	VendorLeftSet bool
	// Budget is the suite's whole budget, for the notes; BudgetLeft, when BudgetSet, is what's
	// left of it for this run.
	Budget     float64
	BudgetLeft float64
	BudgetSet  bool

	Prepare [][]string // commands run in the agent's container before the first turn
	// Grading is the case's directory for grading commands (/grading), ReferenceLib the suite's
	// (/reference-lib), each relative to SuiteDir.
	Grading, ReferenceLib string
	// Reference plays each turn with the scripts in ReferenceDir (relative to SuiteDir) in place
	// of an agent: no harness and no model spend, the same world and checks.
	Reference    bool
	ReferenceDir string
	// Noop, with Reference, plays every turn as the no-op agent: it answers NoopReply and does
	// nothing, for calibration (no proving check may hold for it). No scripts, no harness.
	Noop bool
	// PricesFile is a JSON price table laid over the built-in one (price.Table), for harnesses
	// that report tokens, not dollars (Codex, agy, OpenCode, Pi, Cursor, chat). Prices, when set,
	// is that table already read (and confirmed: the CLI's -confirm-prices), used in its place.
	PricesFile string
	Prices     *price.Custom

	// MCP are the world's MCP servers (mcp.go).
	MCP []MCPServerSpec
	// ListTools, when set, is a remote MCP server whose tools the runner lists itself before the
	// first turn (toolslist.go): initialize and tools/list from the agent's container through the
	// proxy, Header's {{.part}} the credential's placeholder, which the proxy swaps where the
	// credential's placement and scope allow. Its requests are in the turn "prepare". It isn't
	// one of the agent's servers: no harness is configured with it.
	ListTools *MCPServerSpec

	Repo    string // a directory (relative to SuiteDir) copied as the starting workspace
	RepoGit *GitRepo
	Skills  []Skill

	Exclusive []string // machine-wide lock names held for the whole run

	// Sandbox is the sandbox backend ("" for docker).
	Sandbox string
	// Resources cap the agent's container and its offline commands' (zero fields: the defaults,
	// sandbox.DefaultResources).
	Resources sandbox.Resources
	// Locks takes the Exclusive names (nil for this machine's file locks).
	Locks lock.Locker

	// PostSessionNotes, once the session has stopped and before Cleanup, gives notes about it (how
	// it differs from sax.lock): they follow the runner's own notes, before the verdict's.
	PostSessionNotes func(*rec.Record) []string

	// Secrets resolves the secret references (nil: secrets.Default, the invocation's).
	Secrets *secrets.Resolver

	// Replay, for sax fix, serves the agent's reads of the web from a cassette, with the
	// candidate's pages and shims in the candidate arm (replay.go); for a run with candidates
	// (sax run -pages...), the candidate alone, with no cassette.
	Replay *Replay
	// Candidates are the candidate inputs the run was made with, for the record (rec.Candidate):
	// such a run isn't of the live surface.
	Candidates []rec.Candidate

	// Keyless gives the agent every credential as placeholders the proxy never swaps (keyless.go):
	// the vendor answers its requests unauthenticated, with its own 401 or 403. KeylessCap caps
	// the requests to each credential's scope (0: proxy.DefaultKeylessCap).
	Keyless    bool
	KeylessCap int

	// KeepDependencies keeps dependency and cache folders in the snapshots (snapshot.go), which
	// otherwise leave them out.
	KeepDependencies bool

	// Persona answers user (the conversation so far) under system in at most maxTokens tokens,
	// for Handle.Persona: the judge's text model, its spend counted as the judge's (nil: none).
	Persona func(ctx context.Context, system, user string, maxTokens int) (string, error)

	// Launcher, in tests, stands in for Docker.
	Launcher *Launcher
}

// Hooks are the case's functions, run inside the envelope. A nil Reset, Grade or Cleanup is
// skipped; a nil Drive is an incomplete run.
type Hooks struct {
	Reset   func(SetupHandle) error
	Drive   func(Handle)
	Grade   func(GradeHandle)
	Cleanup func(SetupHandle, *rec.Record) error
	// Verify reads the vendor's state for the case's verify steps, phase "before" or "after"
	// (around the session, or around the exercise), recording each read through the handle's
	// Observe. Never run in a keyless run.
	Verify func(h SetupHandle, phase string) error
	// Judge judges the record after Cleanup, with the real values still in the snapshots. It
	// returns no error: a judge that fails is an undecided verdict. An interrupted run isn't
	// judged.
	Judge func(context.Context, *rec.Record, JudgeHandle) verdict.Run
	// Finalize runs on every run after Judge (or where Judge would have: an interrupted run, one
	// whose agent never ran) and before the record is saved: it settles what the record carries
	// whatever happened, such as the judging's spend from Drive on, and returns notes for the
	// verdict, after Judge's.
	Finalize func(*rec.Record) []string
}

// Result is what a run returns: the verdict and record as saved, redacted, and the model whose
// spend a turn didn't count (rec.Record.AgentUnpriced; "" when every turn's was): the run's spend
// is unknown.
type Result struct {
	Verdict  verdict.Run
	Record   *rec.Record
	Unpriced string
	// Unredacted are the run folder's files that may still hold a real value (binary snapshot
	// files holding one, oversized or unreadable ones), relative to it: never uploaded.
	Unredacted []string
}

// stopRun unwinds Drive (or Grade) once a limit stopped the run.
type stopRun struct{}

// errRunTimeout is the run context's cause when Spec.Timeout passes.
var errRunTimeout = errors.New("the run's time limit passed")

// run is one run of one case.
type run struct {
	ctx    context.Context
	spec   Spec
	hooks  Hooks
	h      *harness
	runDir string
	rec    *rec.Record
	order  []string // credential names, in declaration order
	store  secretStore
	sb     sandbox.Instance
	caps   sandbox.Capabilities // the backend's, read before the run (a stand-in's: what its sandbox implements)
	// clockSkew is how far the sandbox's clock is ahead of the host's, when past maxSkew.
	clockSkew time.Duration
	// The sandbox's clock against the host's, at the start and (when it drifted) at collect:
	// skew and the host's time of each reading (measureSkew, remeasureSkew).
	skewStart, skewEnd     time.Duration
	skewStartAt, skewEndAt time.Time
	skewRead, skewDrift    bool
	// skewCollect is the skew read at collect (remeasureSkew), whether or not it was corrected:
	// the clocks' offset closest to grading, which placeLate's arrivals are read by.
	skewCollect     time.Duration
	skewCollectRead bool
	sess            Session
	// proxyRead is how many of the proxy's lines readProxy last read; proxySeen how many the
	// record has taken (collect, then each grading command: newRequests), once collected.
	proxyRead, proxySeen int
	// proxyCache is what proxyLines has read of requests.jsonl, so a read takes only what's new.
	proxyCache proxyCache
	collected  bool
	// remoteCollected says collect read the remote MCP servers' tool calls, remoteCalls how many
	// (lateToolCalls reads the rest once the proxy stops); sessionEnd is the offset collect ended
	// at: a call sent after it is Grade's, never the agent's.
	remoteCollected bool
	remoteCalls     int
	sessionEnd      time.Duration
	given           map[string]bool
	// handedOver are the credentials Session.Handover gave since (handover.go).
	handedOver map[string]bool
	// cliPaths are the harness commands turnSandbox found in root's folders, by name ("" for one
	// not there), under cliMu (a chat session's servers start side by side).
	cliMu    sync.Mutex
	cliPaths map[string]string
	// mcpPasswords are the local MCP servers' proxy passwords, by server.
	mcpPasswords map[string]string
	// mcpSessions are the local MCP servers' session records read at collect, by server
	// (mcpStarts reads them).
	mcpSessions  map[string][]mcp.Session
	last         rec.Turn
	notes        []string
	personaCalls int   // Handle.Persona's replies
	oauthErr     error // an MCP OAuth token the run couldn't store back (mcpoauth.go)

	// meter counts Grader.Client's charges (spend.go).
	meter *proxy.Meter
	// setupMeter and cleanupMeter count Reset's and Cleanup's requests through Setup.Client, and
	// setupSpent is what Reset spent, off the cap the proxy enforces (hostspend.go).
	setupMeter, cleanupMeter *proxy.Meter
	// verifyMeter is the verify reads' meter while they run (verify.go), verifyMeters every one
	// they had, and verifyPosted what the reads before the session spent, posted to the proxy.
	verifyMeter      *proxy.Meter
	verifyBlocked    int
	verifyMeters     []*proxy.Meter
	verifyPosted     proxy.Spend
	verifyBeforeDone bool // the read before the session ran (handle.Start)
	verifySkipped    bool // the read after the session didn't run (the run was canceled): Unobserved
	setupSpent       proxy.Spend
	hostFolded       proxy.Spend // what foldHostSpend has added so far
	// verifyFoldedBlocked is how many verify reads foldHostSpend counted refused so far.
	verifyFoldedBlocked int
	stepsMu             sync.Mutex // steps.jsonl's writes

	prices   map[string]price.Price
	custom   *price.Custom // the -prices table read (nil for none): its lines for the run's models go in the record
	counted  int           // turns that count toward Spec.Turns
	unpriced string        // the model whose spend a turn didn't count (no price, or unreported): the spend so far is unknown
	noted    map[string]bool

	stopOnce   sync.Once // stop
	stopped    bool      // stop ran: the proxy's files are final
	redactOnce sync.Once // redactSnapshots
	mailOnce   sync.Once // stopMail
	mail       mailState
	// sidecars are the run's sidecars (inboxes', the browser), started before Reset; nil for none.
	sidecars   sandbox.Sidecars
	oomKills   int    // the agent's container's OOM kills already noted (noteOOM)
	lastGraded string // the last grading command that ran, whose leftovers' requests are its own
	// gradeStarts are the grading commands in the order they started, each with its start's offset
	// from the run's start: a request is placed by when it arrived (placeLate).
	gradeStarts  []gradeStart
	collecting   bool      // collect is running: r.ctx is its bounded, detached context (detached)
	sidecarsOnce sync.Once // stopSidecars
	browserPass  string    // the browser's proxy password (browser.go)
	// serviceLogsOnce keeps the services' logs once (keepServiceLogs).
	serviceLogsOnce sync.Once
	// The person (person.go): its proxy password, the proxy's CA as its tasks get it, the turn's
	// detection, the tasks it has seen, and how far its signals' files have been read.
	personPass, personCA          string
	personWatch                   *personWatch
	personSeen                    map[string]bool
	personProxyOff, personOpenOff int
	// snapRedaction is what redactSnapshots did.
	snapRedaction snapshotRedaction
	// omitted are the folders the snapshots left out (snapshot.go).
	omitted omissions
	// startTargets are the target folders the start snapshot of /work decided to leave out, in it
	// and every later copy of /work (targetRule); set once, before the session starts.
	startTargets targetRule

	timedOut atomic.Bool // Spec.Timeout passed
	// soft is the running phase's time limit as the provider's waits extend it (nil between
	// phases), under mu; providerExt is the extension the finished phases took; waitSource is where
	// the proxy's waits file is read, set when the harness's session starts.
	// providerHeldCut: the provider's fault (providerFault) is a turn its harness's own time limit
	// ended after the proxy held its calls (common.ProviderHeldCut).
	providerHeldCut bool
	soft            *softLimit
	providerExt     time.Duration
	waitSource      atomic.Pointer[waitSource]
	mu              sync.Mutex
	kill            func() // stops the agent's turn for good (the sandbox's Kill)
	killOnce        sync.Once
	// proxyReadOK: collect read the proxy's requests.jsonl.
	proxyReadOK bool
	// registryFault is the Incomplete a registry's pre-flight failure gave the run (registryFault),
	// and otherFault is set once markIncomplete is given a reason other than the run's first: save
	// marks the run rec.IncompleteRegistry only when that failure is its only one.
	registryFault string
	// providerFault is the Incomplete a turn the model provider refused for a rate limit or quota
	// gave the run (common.ProviderLimited), when the run had no reason before it: incompleteKind
	// marks the run rec.IncompleteProvider only when that failure is its only one.
	providerFault string
	providerTurn  rec.Turn // the turn whose failure providerFault is, for providerSeen's window
	otherFault    bool
	// gradeSkipped is set when the case has Grade and it didn't run (the run was already
	// incomplete): record.json's Unobserved.
	gradeSkipped bool
	// exerciseSkipped is set when the case has an exercise and it didn't run, or ran on a record
	// sax couldn't read whole: record.json's Unobserved.
	exerciseSkipped bool
	// exerciseCollected is set once the exercise's lines were taken (collectExercise): a line the
	// proxy stamped as the app's after that voids it (lateExercise).
	exerciseCollected bool
	// hostSpend is what the run last wrote to the proxy's host file, under hostMu
	// (writeHostSpend): each writer changes its own fields and keeps the rest.
	hostMu    sync.Mutex
	hostSpend proxy.HostSpend
	// vendorRead is the proxy's count of the vendor spend as vendorSpend read it (nil: not read).
	vendorRead *proxy.Spend
	// reportedUSD is the agent's spend as its harness reported it, turn by turn; Record.AgentUSD is
	// the more of it and the proxy's metered count (harnessSeen; harnessspend.go).
	reportedUSD float64
	harnessSeen proxy.HarnessSpend
	harnessRead bool
	// quiesced: quiesce started (it runs once). proxyStopErr is why it couldn't stop the proxy
	// cleanly: what the proxy recorded last may be missing (lateRequests).
	quiesced     bool
	proxyStopErr error
	// rotMu guards what's known of the proxy's refreshed tokens: quiesceDone (the agent was killed
	// and the proxy stopped: its files are final), and the last read of RotatedFile, final when it
	// started after quiesce was done.
	rotMu        sync.Mutex
	quiesceDone  bool
	rotated      []byte
	rotatedErr   error
	rotatedFinal bool
	// lockLost: one of the run's Exclusive leases was taken over by another host (locks.go). A
	// rotated MCP OAuth token isn't written back after it (storeRotated).
	lockLost atomic.Bool

	// agentPath is the agent's PATH as the sandbox started (World.Env's; "" for the images' own): Grade's commands run with it, sax-grade's directory first.
	agentPath string

	// prepareEnd is when Spec.Prepare finished (an offset from Started; 0 without Prepare): the
	// proxy's requests until then are Prepare's.
	prepareEnd time.Duration
	// prepareMark, when set, is the latest time (the sandbox's clock, as the proxy stamps its
	// lines) of the requests recorded once sax's own tools/list ended (toolslist.go): they and
	// every request before them were made before the first turn.
	prepareMark time.Time

	// exec, in tests, stands in for the sandbox's Exec in Grade.
	exec func(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error)
	// execRoot stands in for the sandbox's root exec in tests (the exercise's curl).
	execRoot func(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error)
	// exerciseLines are the proxy's lines read while the exercise settled (collectExercise).
	exerciseLines []rec.Request
	// exerciseLog is the app's log in the sandbox (startApp).
	exerciseLog string
	// isolation, in tests, stands in for the sandbox's grading snapshot and kill (gradesnap.go).
	isolation *gradeIsolation
	// gradeSnapped: the grading snapshot is made; gradeSnapErr: making it failed, so no grading
	// command runs (gradesnap.go).
	gradeSnapped bool
	gradeSnapErr error
}

// Run runs one case end to end and judges it. The record and verdict are also written to the run
// folder as record.json and verdict.json, redacted, and returned as written.
//
// Its phases run in order, each in a file named for it: openFolder (folder.go), acquireLocks
// (locks.go), seedWorkspace (seed.go), startWorld (world.go), reset (reset.go), sessionPhase
// (session.go) and conclude (conclude.go). Its deferred teardown stays here, registered in this
// order (so run in the reverse): the run's cancel, the run folder's release, unlock, finish, and,
// once Reset is called, Cleanup.
func Run(ctx context.Context, spec Spec, hooks Hooks) (Result, error) {
	h := lookupHarness(spec.Harness)
	if h == nil || !h.Agent {
		return Result{}, refuse(fmt.Errorf("unknown harness %q: %s", spec.Harness, harnessapi.AgentList()))
	}
	// Losing an Exclusive lock while the run holds it (a lease another host took over) cancels
	// the run, with ErrLostLock as the cause.
	ctx, cancelRun := context.WithCancelCause(ctx)
	defer cancelRun(nil)
	r, err := newRun(ctx, spec, hooks, h)
	if err != nil {
		return Result{}, refuse(err)
	}
	releaseFolder, err := r.openFolder()
	if err != nil {
		return Result{}, refuse(err)
	}
	defer releaseFolder() // registered first, so given up last, after finish
	unlock, err := r.acquireLocks(ctx, cancelRun)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	// The run's date: set once, from the host's clock, after any wait for a lock and before
	// anything the run renders or sets up, so the whole run (and any judging of it again) reads one.
	r.rec.RunDate = time.Now().UTC().Format(rec.DateLayout)
	// However Run ends (an error, a panic, a canceled context), the sandbox and the files holding
	// real values are removed, once, and the snapshots are redacted.
	defer r.finish()
	if err := r.seedWorkspace(ctx); err != nil {
		return Result{}, err
	}
	if err := r.startWorld(); err != nil {
		return Result{}, err
	}
	// Once Reset has been called, Cleanup runs however the run ends: what a Reset that failed
	// part way (or was interrupted right after) made is still removed. Such a Cleanup sees a
	// record with no session (Started zero) and Incomplete saying why.
	cleanup := r.newCleanup()
	if hooks.Reset != nil {
		defer cleanup.ignoringError() // a panic in Reset, or after it before the session
	}
	if err := r.reset(ctx, cleanup); err != nil {
		// Never started, never saved: its record carries only what Reset and Cleanup spent, so
		// the budgets across runs count it.
		return Result{Record: r.failedRecord()}, err
	}
	if hooks.Reset == nil {
		// Without Reset, Cleanup still undoes what the session made, should sax's own code panic
		// during the session or conclude (Drive's own panics are recovered there).
		defer cleanup.ignoringError()
	}
	interrupted := r.sessionPhase(ctx)
	return r.conclude(ctx, cleanup, interrupted)
}

// AddCustomPrices adds to rc c's custom prices for models (those that priced the run's agent or
// its judging), each model once.
func AddCustomPrices(rc *rec.Record, c *price.Custom, models ...string) {
	for _, l := range c.For(models...) {
		if !slices.ContainsFunc(rc.CustomPrices, func(p rec.CustomPrice) bool { return p.Model == l.Model }) {
			rc.CustomPrices = append(rc.CustomPrices, rec.CustomPrice{Model: l.Model, Price: l.Text, Lower: l.Lower})
		}
	}
}

// newRun is the run's state before anything happens: its record, its price table, and the
// refusals that need nothing made (a keyless run's flows, an unpriced model).
func newRun(ctx context.Context, spec Spec, hooks Hooks, h *harness) (*run, error) {
	r := &run{ctx: ctx, spec: spec, hooks: hooks, h: h, runDir: spec.RunDir, given: map[string]bool{}, noted: map[string]bool{}}
	r.store.creds = map[string]*credRun{}
	r.store.formats, r.store.builtins = spec.Formats, true
	if r.custom = spec.Prices; r.custom == nil && spec.PricesFile != "" {
		c, err := price.ReadCustomFile(spec.PricesFile)
		if err != nil {
			return nil, err
		}
		r.custom = &c
	}
	var err error
	if r.prices, err = r.custom.TableOr(""); err != nil {
		return nil, err
	}
	r.rec = &rec.Record{
		Case:    spec.CaseID,
		RunID:   randomHex(6),
		Harness: rec.Harness{Name: spec.Harness, Model: spec.Model},
		State:   map[string]string{},
		Vars:    map[string]any{},
		Image:   spec.Image, // replaced by the image the sandbox is launched from (startSandbox)
		Wording: spec.WordingID,
	}
	r.rec.SuiteRev = spec.SuiteRev
	r.rec.SaxRev = saxrev.Rev()
	r.rec.RequestCap = max(spec.MaxRequests, 0)
	r.rec.Candidates = spec.Candidates
	if err := r.keylessStart(); err != nil {
		return nil, err
	}
	// The world's own patterns must not reach the harness's model API (checked again on the
	// proxy's config, once credentials are loaded and guards rendered).
	world, err := specWorld(spec)
	if err != nil {
		return nil, err
	}
	if err := refuseHarnessOverlap(h, spec, world); err != nil {
		return nil, err
	}
	if spec.Reference {
		// Scripts play the turns: no agent, no model. The record says so, never the harness whose
		// image the scripts ran in.
		r.rec.Harness = rec.Harness{Name: harnessapi.Reference}
		if spec.Noop {
			r.rec.Harness.Name = NoopHarness
		}
	}
	if err := r.refuseUnpriced(); err != nil {
		return nil, err
	}
	return r, nil
}

// NoopHarness is the record's harness for a no-op agent's run (Spec.Noop).
const NoopHarness = "no-op"

// ErrLostLock is the cause of a run stopped because it lost an Exclusive lock while holding it:
// another run may have used the shared resource at the same time, so the run isn't judged.
var ErrLostLock = errors.New("lost its lock")

// markIncomplete makes the run incomplete for why, unless it already is: the first reason stands.
// A different reason after it sets otherFault, so a run whose registry pre-flight failed
// and that then failed otherwise (the proxy's record, a snapshot) isn't taken for the registry's
// fault alone.
func (r *run) markIncomplete(why string) {
	switch {
	case why == "" || why == r.rec.Incomplete:
	case r.rec.Incomplete == "":
		r.rec.Incomplete = why
	default:
		r.otherFault = true
	}
}

// incompleteKind is the record's IncompleteKind: rec.IncompleteRegistry for a run whose one fault
// was a package registry that didn't answer its pre-flight (the agent never started, no limit
// stopped it, nothing else failed after, the run wasn't interrupted and has no error of its own,
// and the proxy's record shows each failed check reached the registry: preflightSeen);
// rec.IncompleteProvider for a run whose one fault was a turn the model provider refused for a
// rate limit or quota (providerFault: no limit stopped it, nothing else failed before or after,
// the run wasn't interrupted, has no error of its own, and its proxy's record shows the provider
// refusing the harness: providerSeen; or, for a turn its harness's own time limit ended after the
// proxy held its calls, providerHeldMin of held time in it); else "".
func (r *run) incompleteKind() string {
	if r.otherFault || r.rec.Stopped != "" || (r.ctx != nil && r.ctx.Err() != nil) || r.runError() != nil {
		return ""
	}
	switch {
	case r.registryFault != "" && r.rec.Incomplete == r.registryFault && r.sess == nil && len(r.rec.Turns) == 0 &&
		r.proxyReadOK && preflightSeen(r.rec.Preflight, r.rec.Requests):
		return rec.IncompleteRegistry
	case r.providerFault != "" && r.rec.Incomplete == r.providerFault && r.proxyReadOK &&
		(providerSeen(r.rec.Requests, r.providerTurn) || r.providerHeldCut && providerHeld(r.rec.Requests, r.providerTurn) >= providerHeldMin):
		return rec.IncompleteProvider
	}
	return ""
}

// providerSeen reports whether the proxy's record shows the model provider refusing the harness's
// model requests (those carrying the harness's key) for a rate limit or its capacity during turn
// t, as the last thing it answered them then: the last such request from just before the turn started to just after it
// ended was answered 429 (or Anthropic's 529, or a 503 the proxy held through its window and gave
// up on), sent on, not refused or blocked by sax. "Last" is by when the answer came: a request the
// proxy held is ordered at its arrival plus its wait. That's the
// evidence the turn failed for the provider's limit, not for another reason while some other
// request got a 429, and that the failed turn's words are the provider's, not text the model wrote
// (a harness can put the agent's reply in a failed turn's detail).
func providerSeen(reqs []rec.Request, t rec.Turn) bool {
	const before, after = 2 * time.Second, 5 * time.Second
	var last *rec.Request
	answered := func(q *rec.Request) time.Duration { return q.At + time.Duration(q.ProviderWaitMS)*time.Millisecond }
	for i := range reqs {
		q := &reqs[i]
		// The model API's requests only: those that carried the harness's key (not its telemetry, nor
		// anything else sent to its hosts).
		if !q.Harness || !slices.Contains(q.Using, proxy.HarnessCredential) || q.At < t.Start-before || answered(q) > t.End+after {
			continue
		}
		if last == nil || answered(q) >= answered(last) {
			last = q
		}
	}
	return last != nil && last.Blocked == "" && last.Refused == "" && providerRefusal(last.Status, last.ProviderGaveUp)
}

// providerRefusal reports whether a model call's status is its provider's refusal for a rate
// limit or its capacity: 429, Anthropic's 529, or a 503 the proxy held and gave up on.
func providerRefusal(status int, gaveUp bool) bool {
	return status == 429 || status == 529 || status == 503 && gaveUp
}

// providerHeld is how long, in wall-clock time, the proxy held the harness's model calls (those
// carrying its key) through their provider's refusals during turn t: two held at once count once.
func providerHeld(reqs []rec.Request, t rec.Turn) time.Duration {
	var pw providerWaits
	base := time.Time{}
	for _, q := range reqs {
		if !q.Harness || q.ProviderWaitMS <= 0 || !slices.Contains(q.Using, proxy.HarnessCredential) {
			continue
		}
		s := base.Add(q.At)
		pw.spans = append(pw.spans, waitSpan{start: s, end: s.Add(time.Duration(q.ProviderWaitMS) * time.Millisecond)})
	}
	return pw.within(base.Add(t.Start), base.Add(t.End))
}

// NotSavedReason is the Incomplete of a verdict returned when the run's files couldn't be saved.
const NotSavedReason = "the run's files couldn't be saved"

// NotSaved is v returned with a save's error: it never reads as a pass, neither the zero verdict
// (which passes) nor one read back whose file wasn't written. The reason is fixed text, never the
// error's.
func NotSaved(v verdict.Run) verdict.Run {
	if v.Incomplete == "" {
		v.Incomplete = NotSavedReason
	}
	verdict.Settle(&v, verdict.RecordFacts{SaveFailed: true})
	return v
}

// save writes record.json and verdict.json, redacted, and returns them as saved. When saving
// fails, nothing unredacted is returned: a part that couldn't be saved and read back redacted is
// left out (a nil Record when record.json wasn't saved, a verdict holding none of the run's
// assertions or notes when verdict.json wasn't), with the error, and the verdict returned never
// passes (NotSaved).
func (r *run) save(runDir string, v verdict.Run) (Result, error) {
	red := r.redactor()
	// record.json's schema version; verdict.json's is written by its MarshalJSON.
	r.rec.SchemaVersion = verdict.SchemaVersion
	r.rec.AgentUnpriced = r.unpriced
	if r.custom != nil && r.h != nil {
		AddCustomPrices(r.rec, r.custom, r.priceModel(), r.rec.Harness.Model)
	}
	r.rec.IncompleteKind = r.incompleteKind()
	r.rec.Unobserved = r.otherFault || r.gradeSkipped || r.exerciseSkipped || r.verifySkipped
	r.rec.LaterFault = r.otherFault
	var rc *rec.Record // set only once saved and read back redacted
	var errs []error
	recordErr := WriteRedactedJSON(red, filepath.Join(runDir, "record.json"), r.rec, &rc)
	if recordErr != nil {
		errs = append(errs, fmt.Errorf("saving record.json: %w", recordErr))
	}
	// verdict.json says whether the run passed (results.Run.Passed's rule: complete, or cut by its
	// spend limit after its requirements held, and every deciding assertion passed). A run whose
	// record.json wasn't saved never did.
	facts := runfiles.Facts(r.rec)
	facts.SaveFailed = recordErr != nil
	verdict.Settle(&v, facts)
	var vp *verdict.Run // likewise
	if err := WriteRedactedJSON(red, filepath.Join(runDir, "verdict.json"), v, &vp); err != nil {
		errs = append(errs, fmt.Errorf("saving verdict.json: %w", err))
	}
	if rc != nil && r.rec.Trace != nil {
		// Never in record.json: processes.jsonl's as saved, redacted again once judging was done
		// (redactSnapshots), not the copy judging read.
		rc.Trace, _ = runfiles.LoadTrace(runDir, r.rec.Started)
	}
	res := Result{Record: rc, Unpriced: r.unpriced}
	if vp != nil {
		res.Verdict = *vp
	}
	if len(errs) > 0 {
		res.Verdict = NotSaved(res.Verdict)
		return res, errors.Join(errs...)
	}
	res.Unredacted = r.snapRedaction.unsafe
	return res, nil
}

// loadCredentials resolves the real values (the credentials' Secrets and the harness's key, each
// a secret reference: a variable name or a secret manager's URI, in one batch per source) and
// makes placeholders.
func (r *run) loadCredentials() error {
	refs := []string{r.spec.KeyEnv}
	for _, c := range r.spec.Credentials {
		for _, part := range sortedKeys(c.Secrets) {
			refs = append(refs, c.Secrets[part])
		}
	}
	arefs, err := r.accountRefs()
	if err != nil {
		return err
	}
	refs = append(refs, arefs...)
	// A stored MCP OAuth token is read afresh, now that the run holds its lock: another run may
	// have rotated it since this process cached it.
	for _, c := range r.spec.Credentials {
		if c.Flow == FlowMCPOAuth {
			r.resolver().Forget(c.Secrets[MCPOAuthPart])
		}
	}
	vals, err := r.resolver().Resolve(r.ctx, refs)
	if err != nil {
		return fmt.Errorf("reading the run's secrets: %w", err)
	}
	if err := r.loadAccounts(vals); err != nil {
		return err
	}
	for _, c := range r.spec.Credentials {
		if err := checkPlaceholderPrefixes(c); err != nil {
			return err
		}
		for _, part := range sortedKeys(c.RequirePrefix) {
			if _, ok := c.Secrets[part]; !ok || c.RequirePrefix[part] == "" {
				// A prefix that checks nothing would only look like a safeguard.
				return fmt.Errorf("credential %s: RequirePrefix names part %s, which has no secret or an empty prefix", c.Name, part)
			}
		}
		cr := &credRun{c: c, real: map[string]string{}, ph: map[string]string{}}
		for part, ref := range c.Secrets {
			v := vals[ref]
			if v == "" && r.spec.Keyless {
				// The proxy never swaps a keyless run's placeholders, so the run needs no value:
				// the placeholder takes the part's declared shape, and the host has no client for
				// it (client) until Reset issues one.
				cr.ph[part] = unsetPlaceholder(c, part)
				if cr.unset == nil {
					cr.unset = map[string]string{}
				}
				cr.unset[part] = ref
				// Said, so a mistyped variable isn't silent (the reference, never a value).
				r.notes = append(r.notes, fmt.Sprintf("keyless: credential %s: %s isn't set; its placeholder was made from its declared shape", c.Name, secrets.Shown(ref)))
				continue
			}
			if v == "" {
				return fmt.Errorf("credential %s: %s is not set", c.Name, secrets.Shown(ref))
			}
			if len(v) < redact.MinLen {
				return fmt.Errorf("credential %s: %s is shorter than %d characters, too short to redact reliably", c.Name, secrets.Shown(ref), redact.MinLen)
			}
			if pre, ok := c.RequirePrefix[part]; ok && !strings.HasPrefix(v, pre) {
				// Neither the value nor the prefix is shown: a long prefix is much of a key.
				return fmt.Errorf("credential %s: part %s (%s) doesn't start with the prefix its RequirePrefix asks for: is it a live key where a test key belongs?",
					c.Name, part, secrets.Shown(ref))
			}
			if c.Flow == FlowMCPOAuth {
				continue // the bundle: loadMCPOAuth reads it
			}
			cr.real[part] = v
			cr.ph[part] = placeholderFor(c, part, v)
			r.noteDroppedPrefix(c, part, secrets.Shown(ref), v, cr.ph[part])
		}
		if c.Flow == FlowMCPOAuth {
			if err := r.loadMCPOAuth(cr, vals[c.Secrets[MCPOAuthPart]]); err != nil {
				return err
			}
		}
		r.store.creds[c.Name] = cr
		r.order = append(r.order, c.Name)
	}
	keyEnv := r.spec.KeyEnv
	key := vals[keyEnv]
	if r.spec.Reference {
		// A reference run plays the turns with scripts: no harness, no harness key, even when its
		// variable is set (the proxy then holds no "harness" credential, and has no harness hosts).
		key = ""
	} else if key == "" {
		return fmt.Errorf("the harness key %s is not set", secrets.Shown(keyEnv))
	} else if len(key) < redact.MinLen {
		return fmt.Errorf("the harness key %s is shorter than %d characters, too short to redact reliably", secrets.Shown(keyEnv), redact.MinLen)
	}
	prefix := harnessKeyPrefix(key)
	if key != "" {
		// A compatible provider's key goes only under its base URL: a run whose URL wasn't checked
		// (a caller other than run's flags) is refused here, before the key has a scope.
		if err := harnessapi.CheckProviderURL(r.spec.Harness, r.spec.Model, r.spec.ProviderURL); err != nil {
			return err
		}
		r.store.harness = &credRun{
			c: CredentialSpec{Name: proxy.HarnessCredential, Flow: FlowStatic, Scope: harnessScope(r.h, r.spec),
				Placement: map[string][]string{"api_key": harnessPlacement}},
			real: map[string]string{"api_key": key},
			// Shaped like the key past its prefix, and never the key or close to it.
			ph: map[string]string{"api_key": standin.Placeholder(prefix, key, key)},
		}
	}
	r.rec.Placeholders = map[string]string{}
	for name, cr := range r.store.creds {
		for part, ph := range cr.ph {
			r.rec.Placeholders[name+"/"+part] = ph
		}
	}
	if h := r.store.harness; h != nil {
		// The harness key's placeholder is shaped like a key too: Workspace.Secrets keeps it, as
		// the run's redactor does.
		for part, ph := range h.ph {
			r.rec.Placeholders[proxy.HarnessCredential+"/"+part] = ph
		}
	}
	return nil
}

func nthIndex(s string, c byte, n int) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			n--
			if n == 0 {
				return i
			}
		}
	}
	return -1
}

// resolver resolves the run's secret references.
func (r *run) resolver() *secrets.Resolver {
	if r.spec.Secrets != nil {
		return r.spec.Secrets
	}
	return secrets.Default()
}

// secrets are the run's real values, for Workspace.Secrets and the judge's bundle.
func (r *run) secrets() []string { return r.store.values() }

// redactor is the run's redactor (secretStore.redactor).
func (r *run) redactor() *redact.Redactor { return r.store.redactor() }

// redact is the run's redactor applied to b.
func (r *run) redact(b []byte) []byte { return r.redactor().Bytes(b) }

// readPassed adds the real tokens the proxy has handed the agent so far to what the run redacts:
// through the sandbox while one runs, else from the run folder.
func (r *run) readPassed() {
	if r.sb == nil {
		r.store.readPassed(r.runDir)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	b, err := r.sb.ReadProxyFile(ctx, proxy.PassedFile)
	r.store.addPassed(b, err)
	r.readRotated()
}

// credEnv is a credential's agent variables in a run: its placeholders (fresh ones when asked)
// and, for a Signing credential, its real values.
func (r *run) credEnv(name string, fresh bool) (map[string]string, error) {
	cr, ok := r.store.creds[name]
	if !ok {
		return nil, fmt.Errorf("credential %q isn't declared in the world", name)
	}
	return agentVars(cr.c, cr.real, cr.ph, fresh)
}

// drive runs the case's Drive, recovering a panic as an incomplete run.
func (r *run) drive() {
	defer func() {
		if p := recover(); p != nil {
			if _, stop := p.(stopRun); stop {
				return
			}
			r.markIncomplete(fmt.Sprintf("drive: %v", p))
		}
	}()
	if r.hooks.Drive == nil {
		r.rec.Incomplete = "the case has no Drive"
		return
	}
	r.hooks.Drive(handle{r})
	if r.sess == nil && r.rec.Incomplete == "" {
		r.rec.Incomplete = "Drive never started the agent"
	}
}

// collect brings in the proxy's record and snapshots the workspace and home, through the
// sandbox (CopyOut).
func (r *run) collect() {
	if r.sb != nil {
		r.remeasureSkew(r.sb)
	}
	r.readMail()
	r.screenshotBrowser(r.detached())
	r.closeBrowserPages(r.detached())
	r.stopMCP(r.detached())
	r.rec.Requests, r.rec.Issued = r.readProxy()
	r.rec.Lookups = r.readLookups()
	// Collected only when the proxy's lines were read: else lateRequests would count every line
	// as late.
	r.proxySeen, r.collected = r.proxyRead, r.sb != nil && r.proxyReadOK
	r.keylessCollect()
	if pw, ok := r.providerWaitsNow(r.detached()); ok {
		var note string
		if r.rec.ProviderWait, note = providerWaitRecord(pw, time.Time{}); note != "" {
			r.notes = append(r.notes, note)
		}
	}
	r.rec.Fetches = withBrowserFetches(r.rec.Fetches, r.rec.Requests)
	if r.spec.Replay != nil && r.sb != nil {
		r.notes = append(r.notes, replayNotes(r.rec.Requests, r.spec.Replay.Strict)...)
	}
	r.rec.ToolCalls = withToolCalls(r.rec.ToolCalls, r.readToolCalls(true))
	r.checkUnreadToolCalls()
	r.mcpStarts()
	if r.personaCalls > 0 {
		r.notes = append(r.notes, fmt.Sprintf("persona: %d simulated user message(s) written (their spend is the judge's)", r.personaCalls))
	}
	if r.sb == nil {
		return
	}
	snap := filepath.Join(r.runDir, "snap")
	ctx, cancel := context.WithTimeout(r.detached(), 10*time.Minute)
	defer cancel()
	// A snapshot that fails (too big to copy, a copy cut short) leaves the run incomplete: its
	// checks can't be judged on files that aren't there.
	failed := func(what string, err error) {
		if errors.Is(err, fs.ErrNotExist) {
			return // nothing there to copy (a stand-in sandbox's)
		}
		r.notes = append(r.notes, what+" failed: "+err.Error())
		r.markIncomplete("the " + what + " couldn't be taken: " + err.Error())
	}
	if err := r.snapshot(ctx, sandbox.AgentWork, filepath.Join(snap, "work"), "snap/work", "snapshot of /work", r.targetRule(sandbox.AgentWork)); err == nil {
		r.rec.Workspace = "snap/work"
	} else {
		failed("snapshot of /work", err)
	}
	if err := r.snapshot(ctx, sandbox.AgentHome, filepath.Join(snap, "home"), "snap/home", "snapshot of the home", r.targetRule(sandbox.AgentHome)); err != nil {
		failed("snapshot of the home", err)
	} else {
		r.rec.Home = "snap/home"
		r.dropHarnessState(filepath.Join(snap, "home"), func(p string, err error) {
			r.notes = append(r.notes, "snapshot: "+err.Error())
		})
	}
}

// grade runs Grade with the session's world.
func (r *run) grade() {
	defer func() {
		if p := recover(); p != nil {
			if _, stop := p.(stopRun); stop {
				return
			}
			r.markIncomplete(fmt.Sprintf("grade: %v", p)) // the first reason stands, as drive's does
		}
	}()
	if r.sb != nil {
		if err := r.prepareGrading(); err != nil {
			r.notes = append(r.notes, "grade: "+err.Error())
		}
	}
	r.hooks.Grade(gradeHandle{r})
}

// stop stops the sandbox and removes the files holding real values: the proxy's config and its
// list of the real tokens it passed the agent (read one last time first). It runs once, from
// Run's normal path or its deferred finish, whichever comes first.
func (r *run) stop() {
	r.stopOnce.Do(func() {
		defer func() { r.stopped = true }()
		if c, ok := r.sess.(interface{ Close() }); ok {
			c.Close() // a session's own processes (chat's MCP sessions), before the sandbox goes
		}
		if r.sb != nil {
			// Not the run's context, which may be canceled (Ctrl-C), but bounded: a hung docker
			// mustn't keep the files below from being removed.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			// Nothing of the agent's runs, and the proxy has stopped, before the passed-tokens
			// list is read one last time: no token can be passed after it.
			r.quiesce(ctx)
			r.readPassed()
			r.storeRotated(ctx)
			cancel()
			// Stop's own time, whatever storing a token took (a 1Password prompt): long enough
			// to save a big requests.jsonl through a remote daemon (a stalled copy is abandoned
			// sooner, by the backend). Its failure is noted: the run folder's proxy/out may be
			// missing a file, or the record its late requests.
			sctx, scancel := context.WithTimeout(context.Background(), proxyReadTimeout)
			if err := r.sb.Stop(sctx); err != nil { // removes the proxy's config and the list too
				r.notes = append(r.notes, "stopping the sandbox: "+err.Error())
			}
			scancel()
		} else {
			r.readPassed()
			r.storeRotated(context.Background())
		}
		// What a backend (or a test's stand-in, or an older sax) left in the run folder goes too.
		_ = os.Remove(filepath.Join(r.runDir, "proxy", "proxy.json"))
		_ = os.Remove(passedPath(r.runDir))
		_ = os.Remove(rotatedPath(r.runDir))
		// The MCP servers' configuration (placeholders) and the taps' records, now in the record;
		// the person's working folder and the reference scripts' last reply, asks and context (the
		// template's vars, Reset's State: the record keeps them redacted), never redacted.
		for _, d := range []string{"mcp", "person", filepath.Join("sax-ref", "reply"), filepath.Join("sax-ref", "asked"), filepath.Join("sax-ref", "context.json"),
			filepath.Join("sax-ref", "runs.jsonl"), filepath.Join("sax-ref", "wrote")} {
			_ = os.RemoveAll(filepath.Join(r.runDir, d))
		}
		// A copy syncLive was making when the run ended.
		for _, d := range []string{"work.sync", "home.sync", "work.old", "home.old"} {
			_ = sandbox.RemoveInRoot(r.runDir, d)
		}
	})
}

// finish is Run's deferred teardown: stop, redact the snapshots, then close the inboxes and
// remove the sidecars, each at most once.
func (r *run) finish() {
	r.stop()
	r.keepServiceLogs()
	r.redactSnapshots()
	r.stopMail()
	r.stopSidecars() // after the sandbox that shares their network
}

// now is the record so far, for Drive: the proxy's requests to date and the live workspace.
func (r *run) now() *rec.Record {
	r.readMail()
	cp := *r.rec
	cp.Requests, cp.Issued = r.readProxy()
	cp.UnrecognizedSecrets = r.rec.UnrecognizedSecrets // read with the proxy's lines
	cp.ToolCalls = withToolCalls(r.rec.ToolCalls, r.readToolCalls(false))
	cp.Fetches = withBrowserFetches(cp.Fetches, cp.Requests)
	cp.Workspace = "work"
	cp.Home = "home"
	return &cp
}

// syncLive copies the agent's workspace and home, as they are now, over the run folder's work and
// home, which now's record reads: the sandbox shares no folder with the host (Docker copies them
// in at the start), so they're otherwise the starting copies. Each is copied beside and then
// swapped in, so a failed copy leaves the last one. What CopyOut skipped is noted at collect, not
// here.
func (r *run) syncLive() {
	if r.sb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.detached(), 10*time.Minute)
	defer cancel()
	for _, d := range []struct{ path, dir string }{{sandbox.AgentWork, "work"}, {sandbox.AgentHome, "home"}} {
		next, old := d.dir+".sync", d.dir+".old"
		for _, x := range []string{next, old} {
			_ = sandbox.RemoveInRoot(r.runDir, x)
		}
		err := r.copyOmitting(ctx, d.path, filepath.Join(r.runDir, next), r.targetRule(d.path), nil)
		r.sb.CopySkipped()
		if err == nil {
			// The last copy is set aside, not removed, until the new one is in its place.
			cur := filepath.Join(r.runDir, d.dir)
			if err = os.Rename(cur, filepath.Join(r.runDir, old)); err == nil || errors.Is(err, fs.ErrNotExist) {
				if err = os.Rename(filepath.Join(r.runDir, next), cur); err != nil {
					_ = os.Rename(filepath.Join(r.runDir, old), cur)
				}
			}
		}
		for _, x := range []string{next, old} {
			_ = sandbox.RemoveInRoot(r.runDir, x)
		}
		if err != nil {
			r.noteOnce("the record so far may show an older copy of " + d.path + ": " + err.Error())
		}
	}
}

// offline is offline Exec over the run's record.
func (r *run) offline(ctx context.Context) *Offline {
	return NewOffline(ctx, OfflineConfig{RunDir: r.runDir, Record: r.rec, CaseID: r.spec.CaseID, Image: r.rec.Image, Sandbox: r.spec.Sandbox,
		Resources: r.spec.Resources, WorkDir: AgentDir(r.spec.RepoGit), SuiteDir: r.spec.SuiteDir, Grading: r.spec.Grading, ReferenceLib: r.spec.ReferenceLib,
		Credentials: r.spec.Credentials, RenderEnv: r.spec.RenderEnv, CredEnv: r.credEnv, Launcher: r.spec.Launcher,
		Services: r.spec.Services})
}
