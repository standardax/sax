// Package pi drives Pi (npm's @earendil-works/pi-coding-agent) inside a sax sandbox and turns its
// `--mode json` event stream into record events.
//
// Each turn runs
//
//	pi --mode json -p --session-id <id> [--provider <provider> --model <model ID>]
//
// in /work (or the directory WorkDir gives) with the message on stdin, which Pi's print mode reads
// as the prompt (so a message is never read as a flag). The session's ID is chosen when the
// session starts: --session-id creates the session on the first turn and resumes it on later
// ones. Pi asks no approval for its tools and has no sandbox of its own, so commands run in sax's
// Docker sandbox, which is the boundary. Pi's key, a placeholder the proxy swaps on the provider's
// API, is in its own auth.json (or a compatible provider's apiKey in models.json), never in the
// agent's environment (writeKey); its provider's variable (ANTHROPIC_API_KEY, OPENAI_API_KEY, … or
// MODEL_API_KEY for a compatible API) only names it.
package pi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// postTurnTimeout bounds what a session reads after a turn ends (Pi's version), which it reads
// even when the turn's own context is done.
const postTurnTimeout = 30 * time.Second

// turn is one turn's outcome: what the runner records (harness.TurnResult) and what the session
// keeps of Pi's own accounting.
//
// Reply is the turn's last assistant message's text. CostUSD is this turn's cost, computed from
// its usage with the session's price table (Prices): Pi's own cost (from its model catalog) isn't
// used, as every harness that reports tokens is priced from one table. Version is `pi --version`
// in the sandbox ("1.8.0"); Model provider/model, as the assistant messages name it, else the one
// asked for. Events have At as wall-clock offsets from the turn's start (Turn and Source are set by
// the runner).
type turn struct {
	harness.TurnResult
	sessionID string // Pi's session, the ID --session-id takes
	// usage is this turn's tokens: the sum of its assistant messages' (each is one model response;
	// Pi reports each one's own tokens, never a running total).
	usage rec.Usage
	// priced reports whether the price table had Model, so CostUSD is a cost and not just 0.
	priced bool
	// settled says usage is all the turn spent: Pi settled the turn, not aborted, with no
	// response stopped by an error and no retries given up.
	settled bool
}

// result is the turn as the runner records it, for the turn name, with its notes. Pi reports
// tokens per model response, priced from the table.
func (t *turn) result(name string) harness.TurnResult {
	out := t.TurnResult
	out.Usage = harness.Reported(t.usage)
	if !t.priced {
		out.NoPrice(t.Model)
	}
	if !t.settled {
		out.Unreported("pi", name)
	}
	return out
}

// Events are the turn's actions, each in the order the agent started them.
//
// Its fields, for this harness:
//   - Commands: bash calls (codemode scripts' included), with output and exit codes
//   - Edits: writes and edits that applied, relative to /work
//   - Fetches: none: Pi has no web tool (a fetch is a command)
//   - Searches: none: Pi has no web search
//   - Skills: skills loaded: reads of a skill's SKILL.md
//   - Reads: read tool calls, paths as the agent gave them
//   - ToolCalls: MCP tool calls, direct or from codemode scripts
//   - Narrations: assistant messages' text, one per message, the reply's included
//   - Rejected
type Events = rec.Events

// Session is one Pi session in a sandbox.
type Session struct {
	sb      sandbox.Execer
	model   string
	name    string // the model's name in the record and the price table; "" for model
	dir     string // "" means /work
	prices  map[string]price.Price
	id      string
	version common.Version  // `pi --version`: the stream doesn't carry it
	nextCmd int             // Command IDs, unique across the session's turns
	touched map[string]bool // paths the session has read or written, so a whole-file write over one is a modify
}

// Option configures a Session.
type Option func(*Session)

// WorkDir runs Pi in dir (an absolute path in the sandbox) instead of /work: a folder of a cloned
// repository the agent is to work in. Edit paths stay relative to /work.
func WorkDir(dir string) Option { return func(s *Session) { s.dir = dir } }

// Name is the model's name in the record and the price table (sax's provider/model), when the
// harness's CLI names it differently (OpenCode calls Fireworks fireworks-ai).
func Name(m string) Option { return func(s *Session) { s.name = m } }

// Prices sets the price table, by model name (sax's provider/model, else the model ID without its
// provider), that CostUSD is computed from. Without it CostUSD is 0 and Usage carries the tokens.
func Prices(p map[string]price.Price) Option { return func(s *Session) { s.prices = p } }

// SessionID sets the session's ID (a UUID) instead of a random one.
func SessionID(id string) Option { return func(s *Session) { s.id = id } }

// New starts a session; nothing runs until the first Turn. model is provider/model; an empty one
// leaves the choice to Pi.
func New(sb sandbox.Execer, model string, opts ...Option) *Session {
	s := &Session{sb: sb, model: model, touched: map[string]bool{}}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	if s.id == "" {
		s.id = newUUID()
	}
	return s
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// SessionID is Pi's session.
func (s *Session) SessionID() string { return s.id }

// argv is the command line for the next turn.
func (s *Session) argv() []string {
	argv := []string{"pi", "--mode", "json", "-p", "--session-id", s.id}
	// --provider and --model apart: a model ID may hold slashes of its own (an aggregator's
	// qwen/qwen3-coder-next).
	if prov, id, ok := strings.Cut(s.model, "/"); ok {
		argv = append(argv, "--provider", prov, "--model", id)
	} else if s.model != "" {
		argv = append(argv, "--model", s.model)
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
		return turn{}, errors.New("pi: no sandbox")
	}
	p := newParser(&s.nextCmd, s.touched)
	raw, cut, res, execErr := common.RunTurn(ctx, s.sb, s.argv(), common.WorkDir(s.dir), []byte(message), p.line)

	tr, err := p.finish()
	tr.Raw, tr.Cut = raw, cut
	tr.sessionID = s.id
	if tr.Model == "" {
		tr.Model = s.model
	}
	if s.name != "" {
		tr.Model = s.name
	}
	if pr, ok := common.LookupPrice(s.prices, tr.Model); ok {
		tr.CostUSD, tr.priced = pr.Cost(price.Tokens{Input: tr.usage.Input, Cached: tr.usage.Cached, CacheWrite: tr.usage.CacheWrite, Output: tr.usage.Output}), true
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTurnTimeout)
	tr.Version = s.version.Get(rctx, s.sb, []string{"pi", "--version"}, common.LastFieldNoV) // "1.8.0"
	cancel()

	if execErr != nil {
		return tr, errors.Join(fmt.Errorf("pi: running pi: %w", execErr), err) // what the parse said too
	}
	if errors.Is(err, ErrNoResult) {
		return tr, fmt.Errorf("%w (exit %d): %s", err, res.ExitCode, common.Tail(res.Stderr, 2000))
	}
	if err == nil && res.ExitCode != 0 {
		return tr, &common.TurnError{Harness: "pi", Detail: fmt.Sprintf("pi exited %d: %s", res.ExitCode, common.Tail(res.Stderr, 2000))}
	}
	return tr, err
}

func encode(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return nil
	}
	return b
}
