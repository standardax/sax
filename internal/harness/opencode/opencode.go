// Package opencode drives OpenCode (npm's opencode-ai) inside a sax sandbox and turns its
// `run --format json` events into record events.
//
// Each turn runs
//
//	opencode run --format json --auto [--model <provider/model>] [--session <id>]
//
// in /work (or the directory WorkDir gives) with the message on stdin, which `opencode run` reads
// when no message is given on its command line (so a message is never read as a flag). --auto
// approves every permission OpenCode would otherwise ask for (in `run`, an ask is refused and the
// turn may end with nothing); OpenCode has no sandbox of its own, so commands run in sax's Docker
// sandbox, which is the boundary. The first turn's events name OpenCode's session; later turns
// resume it with --session. OpenCode's key, a placeholder the proxy swaps on the provider's API, is
// in its own auth.json (or a compatible provider's apiKey in opencode.json), never in the agent's
// environment (writeKey); its provider's variable (ANTHROPIC_API_KEY, OPENAI_API_KEY, … or
// MODEL_API_KEY for a compatible API) only names it.
package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// stateDirs are OpenCode's own state under the agent's home: its sessions (SQLite), logs and the
// model catalog it caches. Binary files can't be redacted, so the run folder never keeps them; the
// turn's transcript (the stream) is the record of what happened.
var stateDirs = []string{".local/share/opencode", ".cache/opencode"}

// postTurnTimeout bounds each thing a session reads after a turn ends (OpenCode's version, each
// subagent's session), which it reads even when the turn's own context is done: one slow export
// doesn't cost the others theirs.
var postTurnTimeout = 30 * time.Second

// turn is one turn's outcome: what the runner records (harness.TurnResult) and what the session
// keeps of OpenCode's own accounting.
//
// Reply is the turn's last text part. CostUSD is this turn's cost, computed from its usage with
// the session's price table (Prices): OpenCode's own cost (from its model catalog) isn't used, as
// every harness that reports tokens is priced from one table. Version is `opencode --version` in
// the sandbox ("1.19.6"); Model the model asked for (the stream doesn't name it), provider/model.
// Events have At as wall-clock offsets from the turn's start (Turn and Source are set by the
// runner).
type turn struct {
	harness.TurnResult
	sessionID string // OpenCode's session, the ID --session takes
	// usage is this turn's tokens: the sum of its steps' (each step is one model response;
	// OpenCode reports each step's own tokens, never a running total), its subagents' included.
	usage rec.Usage
	// searchMillis is its searches' cost at the search provider's prices, in thousandths of a dollar (searchMillis).
	searchMillis int64
	// priced reports whether the price table had Model, so CostUSD is a cost and not just 0.
	priced bool
	// note says what the turn's record lacks and why: a subagent's session that couldn't be read.
	note string
	// settled says usage is all the turn spent: a step finished the turn with its tokens, no
	// error came, and every subagent's session was read.
	settled bool
}

// result is the turn as the runner records it, for the turn name, with its notes. OpenCode
// reports tokens per step, priced from the table.
func (t *turn) result(name string) harness.TurnResult {
	out := t.TurnResult
	out.Usage = harness.Reported(t.usage)
	if t.note != "" {
		out.Once(t.note)
	}
	if !t.priced {
		out.NoPrice(t.Model)
	}
	if !t.settled {
		out.Unreported("opencode", name)
	}
	return out
}

// Events are the turn's actions, each in the order the agent started them.
//
// Its fields, for this harness:
//   - Commands: bash calls, with output and exit codes
//   - Edits: writes, edits and patches that applied, relative to /work
//   - Fetches: webfetch calls
//   - Searches: websearch and codesearch calls (off unless OpenCode's own provider or its hosted search is on)
//   - Skills: skill tool calls
//   - Reads: read tool calls, paths as the agent gave them
//   - ToolCalls: MCP tool calls
//   - Narrations: text parts, one per part, the reply's included
//   - Rejected: calls OpenCode refused as invalid (an unknown tool, bad arguments)
type Events = rec.Events

// Session is one OpenCode session in a sandbox.
type Session struct {
	sb      sandbox.Execer
	model   string
	name    string // the model's name in the record and the price table; "" for model
	dir     string // "" means /work
	prices  map[string]price.Price
	servers []string // the MCP servers OpenCode is configured with, to split its tool names
	id      string
	version common.Version  // `opencode --version`: the stream doesn't carry it
	nextCmd int             // Command IDs, unique across the session's turns
	written map[string]bool // paths the session has written, so a later write without metadata is a modify
}

// Option configures a Session.
type Option func(*Session)

// WorkDir runs OpenCode in dir (an absolute path in the sandbox) instead of /work: a folder of a
// cloned repository the agent is to work in. Edit paths stay relative to /work.
func WorkDir(dir string) Option { return func(s *Session) { s.dir = dir } }

// Name is the model's name in the record and the price table (sax's provider/model), when the
// harness's CLI names it differently (OpenCode calls Fireworks fireworks-ai).
func Name(m string) Option { return func(s *Session) { s.name = m } }

// Prices sets the price table, by model name (sax's provider/model, else the model ID without its
// provider), that CostUSD is computed from. Without it CostUSD is 0 and Usage carries the tokens.
func Prices(p map[string]price.Price) Option { return func(s *Session) { s.prices = p } }

// MCPServers names the MCP servers OpenCode is given. OpenCode names a server's tool
// <server>_<tool>, so the names are what tells an MCP call from a built-in tool.
func MCPServers(names ...string) Option {
	return func(s *Session) { s.servers = append(s.servers, names...) }
}

// New starts a session; nothing runs until the first Turn. model is provider/model; an empty one
// leaves the choice to OpenCode.
func New(sb sandbox.Execer, model string, opts ...Option) *Session {
	s := &Session{sb: sb, model: model, written: map[string]bool{}}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	return s
}

// SessionID is OpenCode's session once a turn has reported it.
func (s *Session) SessionID() string { return s.id }

// argv is the command line for the next turn.
func (s *Session) argv() []string {
	argv := []string{"opencode", "run", "--format", "json", "--auto"}
	if s.model != "" {
		argv = append(argv, "--model", s.model)
	}
	if s.id != "" {
		argv = append(argv, "--session", s.id)
	}
	return argv
}

// Turn sends message as the turn name and waits for the turn to end. On ErrNoResult or a
// *common.TurnError the TurnResult still holds what was parsed.
func (s *Session) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	t, err := s.turn(ctx, message)
	return t.result(name), err
}

// Close is a no-op: the session has no processes of its own.
func (*Session) Close() {}

func (s *Session) turn(ctx context.Context, message string) (turn, error) {
	if s.sb == nil {
		return turn{}, errors.New("opencode: no sandbox")
	}
	p := newParser(&s.nextCmd, s.written, s.servers)
	raw, cut, res, execErr := common.RunTurn(ctx, s.sb, s.argv(), common.WorkDir(s.dir), []byte(message), p.line)

	note := s.readSubagents(context.WithoutCancel(ctx), p)
	tr, err := p.finish()
	tr.Raw, tr.Cut = raw, cut
	tr.note = note
	tr.settled = p.accounted() && note == "" // note: a subagent's tokens left out
	if tr.sessionID != "" && s.id == "" {
		s.id = tr.sessionID
	}
	tr.Model = s.model
	if s.name != "" {
		tr.Model = s.name
	}
	if pr, ok := common.LookupPrice(s.prices, tr.Model); ok {
		// Its searches run at a hosted search provider, not the model's provider: charged at its price.
		tokens := pr.Cost(price.Tokens{Input: tr.usage.Input, Cached: tr.usage.Cached, CacheWrite: tr.usage.CacheWrite, Output: tr.usage.Output})
		tr.CostUSD, tr.priced = tokens+float64(tr.searchMillis)/1e3, true
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTurnTimeout)
	tr.Version = s.version.Get(rctx, s.sb, []string{"opencode", "--version"}, common.LastFieldNoV) // "1.19.6"
	cancel()

	if execErr != nil {
		return tr, errors.Join(fmt.Errorf("opencode: running opencode: %w", execErr), err) // what the parse said too
	}
	if errors.Is(err, ErrNoResult) {
		return tr, fmt.Errorf("%w (exit %d): %s", err, res.ExitCode, common.Tail(res.Stderr, 2000))
	}
	if err == nil && res.ExitCode != 0 {
		return tr, &common.TurnError{Harness: "opencode", Detail: fmt.Sprintf("opencode exited %d: %s", res.ExitCode, common.Tail(res.Stderr, 2000))}
	}
	return tr, err
}

// readSubagents reads the sessions of the turn's task calls (OpenCode's subagents), whose actions
// aren't in the parent's stream, with `opencode export`, and adds their events and tokens. Each
// export has postTurnTimeout of its own, and all of them subagentsTimeout together.
func (s *Session) readSubagents(ctx context.Context, p *parser) string {
	ctx, cancel := context.WithTimeout(ctx, subagentsTimeout)
	defer cancel()
	var failed []string
	seen := map[string]bool{}
	skipped, read := 0, 0
	for i := 0; i < len(p.tasks); i++ { // a subagent's own tasks are appended as they're read
		t := p.tasks[i]
		if t.session == "" || seen[t.session] {
			continue
		}
		seen[t.session] = true
		if !sessionIDRE.MatchString(t.session) {
			failed = append(failed, fmt.Sprintf("%.40q", t.session)) // not an ID OpenCode gives: never an argument
			continue
		}
		if read >= maxSubagents || ctx.Err() != nil { // only real exports count toward the cap
			skipped++
			continue
		}
		read++
		ectx, cancel := context.WithTimeout(ctx, postTurnTimeout)
		res, err := s.sb.Exec(ectx, []string{"opencode", "export", t.session}, sandbox.ExecOptions{Dir: common.WorkDir(s.dir)})
		cancel()
		if err != nil || res.ExitCode != 0 {
			failed = append(failed, t.session)
			continue
		}
		if err := p.subagent(t, res.Stdout); err != nil {
			failed = append(failed, t.session)
		}
	}
	var notes []string
	if len(failed) > 0 {
		notes = append(notes, fmt.Sprintf("opencode: a subagent's session (%s) couldn't be read: its actions and tokens aren't in the record", strings.Join(failed, ", ")))
	}
	if skipped > 0 {
		notes = append(notes, fmt.Sprintf("opencode: %d subagent session(s) past the first %d, or past %s in all, weren't read: their actions and tokens aren't in the record", skipped, maxSubagents, subagentsTimeout))
	}
	return strings.Join(notes, "; ")
}

// sessionIDRE is an OpenCode session ID (ses_…): a task's session is passed to opencode export
// only when it is one.
var sessionIDRE = regexp.MustCompile(`^ses_[A-Za-z0-9]+$`)

// maxSubagents is how many subagent sessions one turn reads: each export takes up to
// postTurnTimeout, and a subagent's own tasks add more.
const maxSubagents = 32

// subagentsTimeout bounds every export of one turn together.
var subagentsTimeout = 3 * time.Minute

// encode is v as JSON, nil if it's empty.
func encode(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return nil
	}
	return b
}
