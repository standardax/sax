// Package manifest is sax manifest's model of a suite (what a person approves: each case's
// fields, Check's assertions, Drive's turns, what the manifest can't show), its JSON
// (sax.manifest.json, the accepted snapshot), and its texts: the summary, the full text (-v) and
// what changed since an accepted version (-diff). Package sax builds the model, with build.go's
// plain-text parts; this package never imports sax.
package manifest

import (
	"encoding/json"
	"io"
	"slices"

	"github.com/standardax/sax/internal/srcscan"
)

// Wording is a case's wording, or a pick study's prompt, as the manifest shows it.
type Wording struct {
	ID   string
	Text string
}

// Manifest is a suite in plain words: its cases and pick studies, and where they were read from.
type Manifest struct {
	Suite string `json:"suite"`
	// SuiteRev is the suite directory's git commit ("-dirty" when its tracked files differ);
	// AcceptedRev, the one sax.manifest.json was written at ("" when nothing was accepted).
	SuiteRev    string   `json:"suite_rev,omitempty"`
	AcceptedRev string   `json:"accepted_rev,omitempty"`
	Verdicts    string   `json:"verdicts"`
	BudgetUSD   float64  `json:"budget_usd,omitempty"`
	Baselines   []string `json:"baselines,omitempty"`
	Source      string   `json:"source"`
	Lock        string   `json:"lock"`
	// Pinned is the lock's harnesses and their versions in short, for the summary's header
	// ("claude-code 2.1.336"); "" without a lock. Not in the JSON: Lock carries it in full.
	Pinned string `json:"-"`
	Cases  []Case `json:"cases"`
	Picks  []Pick `json:"picks,omitempty"`
}

// Case is one case in plain words: its fields, Check's assertions, Drive's turns and Grade's
// commands, and what the manifest can't show.
type Case struct {
	ID        string            `json:"id"`
	Summary   string            `json:"summary"`
	Skip      string            `json:"skip,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
	Tags      []string          `json:"tags,omitempty"`
	Pages     []string          `json:"pages,omitempty"`
	Sources   []string          `json:"sources,omitempty"`
	Exclusive []string          `json:"exclusive,omitempty"`
	// OneOff and KeyOptional are the case's (sax.Case): what proves its task, and whether it needs
	// its key.
	OneOff      bool `json:"one_off,omitempty"`
	KeyOptional bool `json:"key_optional,omitempty"`
	// Local is the case's (sax.Case): the task doesn't need the vendor, and the app's answer to
	// its exercise, holding the run's token, may prove it.
	Local bool `json:"local,omitempty"`
	// Ready is the case's readiness declaration in words (sax.Case.Ready, ReadyOff), "" when it
	// declares none.
	Ready string `json:"ready,omitempty"`

	World    World     `json:"world"`
	Limits   string    `json:"limits"`
	Wordings []Wording `json:"wordings"`
	Verified string    `json:"verified"`

	Assertions []Assertion `json:"assertions"`
	Metrics    []string    `json:"metrics,omitempty"`

	TurnsFrom string  `json:"turns_from"`
	Turns     []Turn  `json:"turns"`
	DriveNote string  `json:"drive_note,omitempty"`
	Grade     []Grade `json:"grade,omitempty"`
	// Exercise, Verify and ExpectErrors are the case's trying of the work, its reads of the
	// vendor's state and the error answers it asks for (sax.Case); omitted when it has none.
	Exercise     *Exercise       `json:"exercise,omitempty"`
	Verify       []VerifyStep    `json:"verify,omitempty"`
	ExpectErrors []ExpectedError `json:"expect_errors,omitempty"`
	// ExercisePrompt is the text of the turn that asks the agent to try its work (sax.Case's), and
	// Retry what the retry turn fires on when it doesn't hold; omitted when the case has none.
	ExercisePrompt string `json:"exercise_prompt,omitempty"`
	Retry          string `json:"retry,omitempty"`

	CantShow []string `json:"cant_show"`

	// Structured forms of the fields above, for the touches box and manifest -diff; derived
	// from them, so the case's hash leaves them out (StripLocations).
	CredentialSpecs []Cred             `json:"credential_specs,omitempty"`
	GuardSpecs      []GuardSpec        `json:"guard_specs,omitempty"`
	LimitSpec       *LimitSpec         `json:"limit_spec,omitempty"`
	VerifiedBy      string             `json:"verified_by,omitempty"` // reference, accepted, unverified
	FollowUps       []srcscan.FollowUp `json:"follow_ups,omitempty"`
	// DriveBranches are where Drive branches (file:line), and UnreadBranches how many of the
	// branches that send a turn FollowUps doesn't word.
	DriveBranches  []string `json:"drive_branches,omitempty"`
	UnreadBranches int      `json:"unread_branches,omitempty"`
	// SourceRead is whether Drive's literal was found in the suite's source.
	SourceRead bool `json:"source_read,omitempty"`

	// Where Drive, Check, Grade, Reset and Cleanup are, for the can't-show list.
	Where map[string]string `json:"-"`
}

// World is a case's world in plain words.
type World struct {
	Sandbox     string   `json:"sandbox"`
	Repo        string   `json:"repo,omitempty"`
	RepoGit     string   `json:"repo_git,omitempty"`
	Skills      []string `json:"skills,omitempty"`
	Env         []string `json:"env,omitempty"` // names only
	SetupFiles  string   `json:"setup_files,omitempty"`
	Prepare     []string `json:"prepare,omitempty"`
	Services    []string `json:"services,omitempty"`
	Credentials []string `json:"credentials,omitempty"`
	Guards      []string `json:"guards,omitempty"`
	MCP         []string `json:"mcp,omitempty"`
	Inboxes     []string `json:"inboxes,omitempty"`
	Person      string   `json:"person,omitempty"`
	Browser     bool     `json:"browser,omitempty"`
	Reset       string   `json:"reset,omitempty"`
	Cleanup     string   `json:"cleanup,omitempty"`
}

// Assertion is one of Check's assertions in plain words, with its kind, source and role.
type Assertion struct {
	Kind   string   `json:"kind"` // require, never, keep
	Text   string   `json:"text"`
	Name   string   `json:"name,omitempty"` // Assertion.As
	Source string   `json:"source"`         // code, judged
	Role   string   `json:"role"`           // decides, advises
	Group  []string `json:"group,omitempty"`
	Branch []string `json:"branch,omitempty"`
	Custom bool     `json:"custom,omitempty"`
	Where  string   `json:"where,omitempty"`
}

// Exercise is a case's exercise: the app's start command, its ready URL and the requests sax sends
// it, waits as Go durations.
type Exercise struct {
	Start       []string          `json:"start"`
	Ready       string            `json:"ready"`
	ReadyWithin string            `json:"ready_within"`
	Requests    []ExerciseRequest `json:"requests"`
	Settle      string            `json:"settle"` // "within W, until idle I"
	// AppState are the app's files sax reads before the app starts and after the window closes.
	AppState []string `json:"app_state,omitempty"`
}

// ExerciseRequest is one request an exercise sends the app.
type ExerciseRequest struct {
	ID     string            `json:"id"`
	Method string            `json:"method"`
	URL    string            `json:"url"`
	Header map[string]string `json:"header,omitempty"`
	Body   string            `json:"body,omitempty"`
	Within string            `json:"within"`
}

// VerifyStep is a verify step a case reads the vendor's state with: its name, and, from a config,
// the step as written (its URL, credential, method, headers and the rest).
type VerifyStep struct {
	Name string `json:"name"`
	Spec string `json:"spec,omitempty"`
}

// ExpectedError is an error answer a case asks for on purpose.
type ExpectedError struct {
	Endpoint string `json:"endpoint"`
	Statuses []int  `json:"statuses"`
	Why      string `json:"why,omitempty"`
}

// Turn is one of Drive's turns.
type Turn struct {
	N       int    `json:"n"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Reply   string `json:"reply,omitempty"` // from a reference run
}

// Grade is one of Grade's commands.
type Grade struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Checks  []string `json:"checks,omitempty"` // the checks it reported, from a reference run
	Script  string   `json:"script,omitempty"` // where its source is
}

// Pick is a pick study in plain words.
type Pick struct {
	ID      string    `json:"id"`
	Segment string    `json:"segment"`
	Peers   []string  `json:"peers"`
	Prompts []Wording `json:"prompts"`
	Modes   []string  `json:"modes"`
	Current []string  `json:"current,omitempty"`
	// Repo is the starter folder the agent works in, relative to the suite directory; "" for none.
	Repo string `json:"repo,omitempty"`
	// Followup is the follow-up turn the agent runs send after the answer; "" for none.
	Followup string `json:"followup,omitempty"`
	Runs     string `json:"runs"`
	Cap      string `json:"cap"`
	// The runs and the cap as numbers, for the summary and -diff.
	MinRuns int     `json:"min_runs,omitempty"`
	MaxRuns int     `json:"max_runs,omitempty"`
	MaxUSD  float64 `json:"max_usd,omitempty"`
}

// Cred is a credential in structured form: for the touches box and manifest -diff.
type Cred struct {
	Name  string   `json:"name"`
	Flow  string   `json:"flow"`
	Scope []string `json:"scope,omitempty"`
	// TokenURL is where a client-credentials flow exchanges its parts (the proxy swaps the real
	// secret in there); "" for another flow, and in snapshots from before it.
	TokenURL string `json:"token_url,omitempty"`
	// Secrets are, per part, the reference its real value is read from (never a value).
	Secrets map[string]string `json:"secrets,omitempty"`
	// AgentGets is what the agent holds: "placeholders", "real tokens" (PassTokens) or "the real
	// secret" (Signing).
	AgentGets string `json:"agent_gets"`
	// Placement is, per part, where the proxy swaps its placeholder (Credential.Placement).
	Placement map[string][]string `json:"placement,omitempty"`
	Live      bool                `json:"live,omitempty"`
	// Given is when Drive gives it on empty replies: "start", "turn N", or "" for never.
	Given string `json:"given,omitempty"`
}

// GuardSpec is a guard in structured form: what it blocks (To, by Method; MCP tools on Server;
// a GraphQL operation), the patterns it leaves out (Except) and its conditions (When).
type GuardSpec struct {
	Name   string   `json:"name"`
	Method string   `json:"method,omitempty"` // "" for any
	To     []string `json:"to,omitempty"`
	Except []string `json:"except,omitempty"`
	When   []string `json:"when,omitempty"`
	Server string   `json:"server,omitempty"`
	Tools  []string `json:"tools,omitempty"`
}

// LimitSpec is a case's limits in structured form.
type LimitSpec struct {
	Turns         int     `json:"turns,omitempty"`
	USD           float64 `json:"usd,omitempty"`
	TimeoutSec    float64 `json:"timeout_s,omitempty"`
	VendorUSD     float64 `json:"vendor_usd,omitempty"`
	CaseVendorUSD float64 `json:"case_vendor_usd,omitempty"`
	// GradeVendorUSD is grading's own vendor allowance, apart from VendorUSD (0: it shares it).
	GradeVendorUSD float64  `json:"grade_vendor_usd,omitempty"`
	Charges        []string `json:"charges,omitempty"`
	// MaxRequests is the attempt's cap on the agent's requests carrying a run credential (0: none).
	MaxRequests int `json:"max_requests,omitempty"`
}

// StripLocations clears file positions, so a case's hash doesn't change when code moves.
func (m *Case) StripLocations() {
	for i := range m.Assertions {
		m.Assertions[i].Where = ""
		m.Assertions[i].Name = "" // a name is how the report shows it, not what it checks
	}
	m.Where = nil
	m.Verified = "" // the lock's acceptance isn't part of the case
	m.World.Reset, m.World.Cleanup = boolText(m.World.Reset != ""), boolText(m.World.Cleanup != "")
	m.CantShow = nil
	m.DriveNote = ""
	for i := range m.Grade {
		m.Grade[i].Script = ""
	}
	m.CredentialSpecs, m.GuardSpecs, m.LimitSpec, m.VerifiedBy = nil, nil, nil, ""
	m.FollowUps, m.DriveBranches, m.UnreadBranches, m.SourceRead = nil, nil, 0, false
}

func boolText(b bool) string {
	if b {
		return "yes"
	}
	return ""
}

// WriteJSON writes v as indented JSON (manifest -json, and -diff -json).
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// Options configures the manifest: where the suite is, and how it's printed.
type Options struct {
	SuiteDir string // the suite's package directory (default "."): its source, Repo and lock
	// ReferenceRun is a saved run folder (or a validate -live run folder holding one folder per
	// case) whose turns stand for Drive's.
	ReferenceRun string
	JSON         bool
	// CasesOnly leaves out the pick studies (a manifest of one case or a selection).
	CasesOnly bool
	// Verbose prints the full text: every field, each check's matcher text, Drive's turns and
	// branches with their line numbers (manifest -v).
	Verbose bool
	// ASCII prints [ ], | and -> in place of ☐, · and → (NO_COLOR or TERM=dumb).
	ASCII bool
	// Diff prints what changed since an accepted version instead of the manifest: "accepted"
	// (the suite's sax.manifest.json, which accept writes), a file a manifest -json wrote, or a
	// git revision whose sax.manifest.json is read.
	Diff string
}

// Render writes m as o asks: the summary a person approves, the full text with Verbose, JSON, or
// with Diff what changed since an accepted version (only m's cases, when CasesOnly).
func Render(w io.Writer, m Manifest, o Options) error {
	switch {
	case o.Diff != "":
		old, from, err := ReadFrom(o.SuiteDir, o.Diff)
		if err != nil {
			return err
		}
		if o.CasesOnly { // a case or a selection: compare those cases alone
			old.Picks = nil
			old.Cases = slices.DeleteFunc(old.Cases, func(oc Case) bool {
				return !slices.ContainsFunc(m.Cases, func(c Case) bool { return c.ID == oc.ID })
			})
		}
		if o.JSON {
			return WriteJSON(w, Compare(old, m))
		}
		PrintDiff(w, Compare(old, m), m.Suite, from, o.ASCII)
	case o.JSON:
		return WriteJSON(w, m)
	case o.Verbose:
		PrintFull(w, m, o.ASCII)
	default:
		PrintSummary(w, m, o.ASCII)
	}
	return nil
}
