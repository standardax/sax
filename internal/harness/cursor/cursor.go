// Package cursor drives the Cursor CLI (cursor-agent, Cursor's headless agent) inside a sax
// sandbox and turns its stream-json output into record events.
//
// Each turn runs
//
//	cursor-agent -p --output-format stream-json --force --trust --approve-mcps --sandbox disabled
//	    --disable-auto-update [--api-key <key>] [--model <model>] [--resume <chat ID>] -- <message>
//
// in /work (or the directory WorkDir gives). Print mode takes the prompt only as an argument (it
// never reads stdin), so the message follows "--" and is never read as a flag. The first turn's
// stream names the chat (session_id), which later turns resume. --force runs every tool without
// asking (and approves Cursor's web search and fetch), --trust skips the workspace prompt,
// --approve-mcps starts the configured MCP servers without asking, and --sandbox disabled keeps
// Cursor's own command sandbox off: sax's Docker sandbox is the boundary. --disable-auto-update
// keeps the pinned version (and its background switch to another install) from changing. Cursor's key
// (a placeholder the proxy swaps only on the request that exchanges it for a session token) is on
// its command line, --api-key: Cursor reads it otherwise only from CURSOR_API_KEY, which every
// command the agent runs would see.
package cursor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// stateDirs are Cursor's own state under the agent's home: its chats (SQLite) and Node's compile
// cache for it, binary stores redaction can't clean.
var stateDirs = []string{".cursor/chats", ".cache/cursor-compile-cache"}

// MaxMessage is the longest message a turn takes, in bytes: print mode takes the prompt only as a
// command-line argument, and Linux caps one argument at 128 KiB (MAX_ARG_STRLEN).
const MaxMessage = 128<<10 - 1

// postTurnTimeout bounds what a session reads after a turn ends (Cursor's version), which it reads
// even when the turn's own context is done.
const postTurnTimeout = 30 * time.Second

// turn is one turn's outcome: what the runner records (harness.TurnResult) and what the session
// keeps of Cursor's own accounting.
//
// Reply is the turn's last text: what the agent said after its last tool call. CostUSD is this
// turn's cost, computed from its usage with the session's price table (Prices) for Model: Cursor
// reports tokens, not dollars, and bills them on the account's own plan; with no price for the
// model, or no tokens reported, the cost is unknown. Version is `cursor-agent --version` in the
// sandbox ("2026.12.04-3564be9"). Model is the model asked for, else the name Cursor's stream gives
// it (its display name, e.g. "Auto"). Events have At as wall-clock offsets from the turn's start
// (Turn and Source are set by the runner).
type turn struct {
	harness.TurnResult
	sessionID string // Cursor's chat, the ID --resume takes
	// resumeNote says the turn's session ID wasn't one to resume (common.ResumeID).
	resumeNote string
	// usage is this turn's tokens, as the stream's result reports them (else the sum of its
	// per-model-call reports); hasUsage is false when Cursor reported none.
	usage    rec.Usage
	hasUsage bool
	// settled says Cursor wrote the turn's result: without it, the usage of the model calls so
	// far isn't what the turn spent (a call in flight isn't in it).
	settled bool
	// displayName is the name Cursor's stream gives the model, whatever was asked.
	displayName string
	// priced reports whether the price table had Model, so CostUSD is a cost and not just 0.
	priced bool
}

// tokens is the turn's usage for the record, nil when Cursor reported none.
func (t *turn) tokens() *rec.Usage {
	if !t.hasUsage {
		return nil
	}
	u := t.usage
	return &u
}

// result is the turn as the runner records it, for the turn name, with its notes. Cursor reports
// tokens per turn, priced from the table by the model asked for, else by the name Cursor gives the
// one it chose.
func (t *turn) result(name string) harness.TurnResult {
	out := t.TurnResult
	out.Usage = t.tokens()
	if t.displayName != "" {
		out.Once("cursor: Cursor named the model " + t.displayName)
	}
	if t.resumeNote != "" {
		out.Notes = append(out.Notes, t.resumeNote)
	}
	if t.hasUsage && !t.priced {
		out.NoPrice(t.Model)
	}
	if !t.hasUsage || !t.settled {
		// No tokens to price, or no result to say the calls' tokens are all of them: the spend
		// is unknown, whatever the table holds, each turn's said.
		out.Unreported("cursor", name)
	}
	return out
}

// Events are the turn's actions, each in the order the agent started them.
//
// Its fields, for this harness:
//   - Commands: shell calls, with output and exit codes
//   - Edits: edits, writes and deletes that applied, relative to /work
//   - Fetches: Cursor's web fetches
//   - Searches: Cursor's web searches (and X searches)
//   - Skills: skills loaded: reads of a skill's SKILL.md
//   - Reads: read tool calls, paths as the agent gave them
//   - ToolCalls: MCP tool calls, and tools sax doesn't map (Server "")
//   - Narrations: the agent's text between its tool calls, the reply's included
//   - Rejected
type Events = rec.Events

// Session is one Cursor chat in a sandbox.
type Session struct {
	sb      sandbox.Execer
	model   string
	key     string // the run's key, on the command line (--api-key); "" leaves it to CURSOR_API_KEY
	dir     string // "" means /work
	prices  map[string]price.Price
	id      string          // the chat, once the first turn named it
	version common.Version  // `cursor-agent --version`: the stream doesn't carry it
	nextCmd int             // Command IDs, unique across the session's turns
	touched map[string]bool // paths the session has read or written, so an edit of one is a modify
}

// Option configures a Session.
type Option func(*Session)

// WorkDir runs Cursor in dir (an absolute path in the sandbox) instead of /work: a folder of a
// cloned repository the agent is to work in. Edit paths stay relative to /work.
func WorkDir(dir string) Option { return func(s *Session) { s.dir = dir } }

// APIKey gives Cursor its key on its command line (--api-key) rather than in the environment,
// where every command the agent runs would see it (guarantees.md).
func APIKey(key string) Option { return func(s *Session) { s.key = key } }

// Prices sets the price table, by model, that CostUSD is computed from. Without it CostUSD is 0
// and Usage carries the tokens.
func Prices(p map[string]price.Price) Option { return func(s *Session) { s.prices = p } }

// New starts a session; nothing runs until the first Turn. model is a model Cursor's --model
// takes; an empty one leaves the choice to Cursor.
func New(sb sandbox.Execer, model string, opts ...Option) *Session {
	s := &Session{sb: sb, model: model, touched: map[string]bool{}}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	return s
}

// SessionID is Cursor's chat: "" until the first turn's stream named it.
func (s *Session) SessionID() string { return s.id }

// Argv is the command line for a turn: model "" leaves the choice to Cursor, key "" leaves its key
// to CURSOR_API_KEY, and chat "" starts a new chat.
func Argv(model, key, chat, message string) []string {
	argv := []string{"cursor-agent", "-p", "--output-format", "stream-json", "--force", "--trust", "--approve-mcps",
		"--sandbox", "disabled", "--disable-auto-update"}
	if key != "" {
		argv = append(argv, "--api-key", key)
	}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	if chat != "" {
		argv = append(argv, "--resume", chat)
	}
	return append(argv, "--", message)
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
		return turn{}, errors.New("cursor: no sandbox")
	}
	if len(message) > MaxMessage {
		return turn{}, fmt.Errorf("cursor: the message is too long (%d bytes): cursor-agent takes it as one command-line argument, at most %d bytes", len(message), MaxMessage)
	}
	p := newParser(&s.nextCmd, s.touched)
	raw, cut, res, execErr := common.RunTurn(ctx, s.sb, Argv(s.model, s.key, s.id, message), common.WorkDir(s.dir), nil, p.line)

	tr, err := p.finish()
	tr.Raw, tr.Cut = raw, cut
	if tr.sessionID != "" && s.id == "" {
		if common.ResumeID(tr.sessionID) {
			s.id = tr.sessionID
		} else {
			tr.resumeNote = common.ResumeNote("cursor", tr.sessionID)
		}
	}
	tr.sessionID = s.id
	tr.Model = s.model
	if tr.Model == "" {
		tr.Model = tr.displayName
	}
	if pr, ok := s.prices[tr.Model]; ok && tr.Model != "" && tr.hasUsage {
		// Cursor bills its searches (web and X, failed ones too) on the account's plan, at no published
		// fee: estimated at the model's own search fee, else the higher of OpenAI's and Google's published fees (price.HighestWebSearch).
		t := price.Tokens{Input: tr.usage.Input, Cached: tr.usage.Cached, CacheWrite: tr.usage.CacheWrite, Output: tr.usage.Output,
			Searches: int64(len(tr.Events.Searches))}
		tr.CostUSD, tr.priced = pr.SearchFeeOr(price.HighestWebSearch).Cost(t), true
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTurnTimeout)
	tr.Version = s.version.Get(rctx, s.sb, []string{"cursor-agent", "--version"}, common.LastFieldNoV) // "2026.12.04-3564be9"
	cancel()

	if execErr != nil {
		return tr, errors.Join(fmt.Errorf("cursor: running cursor-agent: %w", execErr), err) // what the parse said too
	}
	if errors.Is(err, ErrNoResult) {
		return tr, fmt.Errorf("%w (exit %d): %s", err, res.ExitCode, common.Tail(res.Stderr, 2000))
	}
	if err == nil && res.ExitCode != 0 {
		return tr, &common.TurnError{Harness: "cursor", Detail: fmt.Sprintf("cursor-agent exited %d: %s", res.ExitCode, common.Tail(res.Stderr, 2000))}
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
