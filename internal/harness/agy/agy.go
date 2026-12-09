// Package agy drives Google's Antigravity CLI (agy) inside a sax sandbox and turns its
// `--output-format stream-json` events into record events.
//
// Each turn runs
//
//	agy --model <model> --output-format stream-json --input-format stream-json \
//	    --dangerously-skip-permissions --settings '{"modelProvider":"gemini"}' \
//	    [--print-timeout <d>] [--conversation <id>] -p=
//
// in /work (or the directory WorkDir gives) with the message on stdin, as one stream-json input
// line ({"event":"user","message":{"role":"user","content":...}}): agy's -p takes the prompt as
// its value, so a message on the command line could be read as a flag, and stdin has no length
// limit. --dangerously-skip-permissions approves every tool (in -p, a tool needing approval is
// otherwise refused and the turn may end with nothing); agy's own terminal sandbox is off unless
// --sandbox is given, so commands run in sax's Docker sandbox, which is the boundary. --settings
// applies settings to this run only, never saved: modelProvider "gemini" makes agy use
// GEMINI_API_KEY from the environment (a placeholder the proxy swaps on
// generativelanguage.googleapis.com) instead of starting a Google sign-in, and nothing is written
// to the agent's home for it. The image turns agy's auto-update off (AGY_CLI_DISABLE_AUTO_UPDATE).
//
// --print-timeout is the run's remaining time less a margin, so agy ends a turn the run's
// Limits.Timeout is about to cut with its partial events flushed, and exits 3. The first turn's
// init event names agy's conversation; later turns resume it with --conversation.
package agy

import (
	"context"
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

// Settings are the settings.json keys each turn passes with --settings.
const Settings = `{"modelProvider":"gemini"}`

// StateDir is agy's own state under the agent's home: conversations (SQLite), summaries and
// protobuf files, logs and the binaries it unpacks. Binary files can't be redacted, so the run
// folder never keeps it; the turn's transcript (the stream) is the record of what happened.
const StateDir = ".gemini/antigravity-cli"

// postTurnTimeout bounds what a session reads after a turn ends (agy's version, its transcript),
// which it reads even when the turn's own context is done.
const postTurnTimeout = 30 * time.Second

// APIModel is the Gemini API's name for one of agy's models: agy names a model's thinking levels
// as models of their own (gemini-4-neon-medium is gemini-4-neon at medium thinking).
func APIModel(model string) string {
	for _, level := range []string{"-low", "-medium", "-high", "-xhigh", "-max"} {
		if m, ok := strings.CutSuffix(model, level); ok && m != "" {
			return m
		}
	}
	return model
}

// turn is one turn's outcome: what the runner records (harness.TurnResult) and what the session
// keeps of agy's own accounting.
//
// Reply is the result's response, else the last agent response's text so far. CostUSD is this
// turn's cost, computed from its usage with the session's price table (Prices): agy reports
// tokens, never a cost, so with no price for the model it's 0. Version is `agy --version` in the
// sandbox ("1.5.24"); Model the model the init event names, else the one asked for. Events have At
// as wall-clock offsets from the turn's start (Turn and Source are set by the runner).
type turn struct {
	harness.TurnResult
	conversationID string // agy's conversation, the ID --conversation takes
	// resumeNote says the turn's conversation ID wasn't one to resume (common.ResumeID).
	resumeNote string
	// usage is this turn's tokens. agy's result reports the conversation's running total (a
	// resumed conversation's includes its earlier turns), so it's that total less the previous
	// turn's; with no result, the sum of the turn's steps. totalUsage is the total as reported.
	usage, totalUsage Usage
	// priced reports whether the price table had Model, so CostUSD is a cost and not just 0.
	priced bool
	// reported says agy reported the turn's total: a result with usage that isn't agy's own print
	// timeout. Without it, usage is what the steps reported (a cut stream), and the step in flight
	// isn't in it.
	reported bool
	// finishedReason is why the turn ended early, as the result says: print_timeout,
	// interrupted, error; "" when it finished normally.
	finishedReason string
	// note says what the turn's record lacks and why: its searches' results when agy's
	// transcript couldn't be read (Transcripts).
	note string
}

// tokens is the turn's usage for the record, in Codex's form (input including cached, output
// including reasoning), nil when the turn reported none (not 0 tokens).
func (t *turn) tokens() *rec.Usage {
	pt := t.usage.Tokens()
	if pt == (price.Tokens{}) && t.usage.ThinkingTokens == 0 {
		return nil
	}
	return &rec.Usage{Input: pt.Input, Cached: pt.Cached, Output: pt.Output, Reasoning: t.usage.ThinkingTokens}
}

// result is the turn as the runner records it, for the turn name, with its notes. agy reports
// tokens, not dollars.
func (t *turn) result(name string) harness.TurnResult {
	out := t.TurnResult
	out.Usage = t.tokens()
	if t.note != "" {
		out.Once(t.note)
	}
	if t.resumeNote != "" {
		out.Notes = append(out.Notes, t.resumeNote)
	}
	if !t.priced {
		out.NoPrice(t.Model)
	}
	if !t.reported {
		out.Unreported("agy", name)
	}
	return out
}

// Usage is token usage as agy reports it. InputTokens excludes CacheReadTokens, and
// OutputTokens includes ThinkingTokens (TotalTokens is InputTokens plus OutputTokens).
type Usage struct {
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	ThinkingTokens  int64 `json:"thinking_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
	TotalTokens     int64 `json:"total_tokens"`
}

// Tokens is u in the price table's accounting: input including cached, output including
// thinking.
func (u Usage) Tokens() price.Tokens {
	return price.Tokens{Input: u.InputTokens + u.CacheReadTokens, Cached: u.CacheReadTokens, Output: u.OutputTokens}
}

func (u Usage) add(v Usage) Usage {
	return Usage{
		InputTokens:     u.InputTokens + v.InputTokens,
		OutputTokens:    u.OutputTokens + v.OutputTokens,
		ThinkingTokens:  u.ThinkingTokens + v.ThinkingTokens,
		CacheReadTokens: u.CacheReadTokens + v.CacheReadTokens,
		TotalTokens:     u.TotalTokens + v.TotalTokens,
	}
}

// less reports whether u is below prev in any field: not a running total that includes prev.
func (u Usage) less(prev Usage) bool {
	return u.InputTokens < prev.InputTokens || u.OutputTokens < prev.OutputTokens ||
		u.ThinkingTokens < prev.ThinkingTokens || u.CacheReadTokens < prev.CacheReadTokens ||
		u.TotalTokens < prev.TotalTokens
}

func (u Usage) minus(prev Usage) Usage {
	return Usage{
		InputTokens:     u.InputTokens - prev.InputTokens,
		OutputTokens:    u.OutputTokens - prev.OutputTokens,
		ThinkingTokens:  u.ThinkingTokens - prev.ThinkingTokens,
		CacheReadTokens: u.CacheReadTokens - prev.CacheReadTokens,
		TotalTokens:     u.TotalTokens - prev.TotalTokens,
	}
}

// Events are the turn's actions, each in the order the agent started them.
//
// Its fields, for this harness:
//   - Commands: run_command steps, with output and exit codes
//   - Edits: file writes and edits that applied, relative to /work
//   - Fetches: URL reads
//   - Searches: web searches
//   - Skills: none: agy has no skill tool sax sees
//   - Reads: read_file steps, paths as the agent gave them
//   - ToolCalls: MCP tool calls
//   - Narrations: agent_response steps' text, one per step, the reply's included
//   - Rejected: none: agy reports no refused tool calls
type Events = rec.Events

// Session is one agy conversation in a sandbox.
type Session struct {
	sb        sandbox.Execer
	model     string
	dir       string // "" means /work
	prices    map[string]price.Price
	now       func() time.Time
	id        string
	version   common.Version // `agy --version`: the stream doesn't carry it
	lastTotal Usage
	nextCmd   int             // Command IDs, unique across the session's turns
	written   map[string]bool // paths the session has written, so a later whole-file write is a modify
	copyOut   sandbox.Copier  // Transcripts
	home      string
}

// Option configures a Session.
type Option func(*Session)

// WorkDir runs agy in dir (an absolute path in the sandbox) instead of /work: a folder of a
// cloned repository the agent is to work in. Edit paths stay relative to /work.
func WorkDir(dir string) Option { return func(s *Session) { s.dir = dir } }

// Prices sets the price table, by model name, that CostUSD is computed from. agy reports no cost:
// without the option the session's table is empty, so CostUSD is 0 and Usage carries the tokens
// (the runner gives it sax's built-in table, price.Table).
func Prices(p map[string]price.Price) Option { return func(s *Session) { s.prices = p } }

// New starts a session; nothing runs until the first Turn. An empty model leaves the choice to
// agy.
func New(sb sandbox.Execer, model string, opts ...Option) *Session {
	s := &Session{sb: sb, model: model, now: time.Now, written: map[string]bool{}}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	return s
}

// ConversationID is agy's conversation once a turn has reported it.
func (s *Session) ConversationID() string { return s.id }

// argv is the command line for the next turn; printTimeout "" gives agy no limit.
func (s *Session) argv(printTimeout string) []string {
	argv := []string{"agy"}
	if s.model != "" {
		argv = append(argv, "--model", s.model)
	}
	argv = append(argv, "--output-format", "stream-json", "--input-format", "stream-json",
		"--dangerously-skip-permissions", "--settings", Settings)
	if printTimeout != "" {
		argv = append(argv, "--print-timeout", printTimeout)
	}
	if s.id != "" {
		argv = append(argv, "--conversation", s.id)
	}
	return append(argv, "-p=")
}

// printTimeout is the time agy may take: until ctx's deadline, less a margin (a tenth of what's
// left, at most 15s) so agy can end the turn and print it before the run is cut; "" without a
// deadline.
func printTimeout(ctx context.Context, now time.Time) string {
	dl, ok := ctx.Deadline()
	if !ok {
		return ""
	}
	left := dl.Sub(now)
	d := left - min(15*time.Second, left/10)
	if d < time.Second {
		d = time.Second
	}
	return fmt.Sprintf("%ds", int64(d/time.Second))
}

// input is the message as agy's one stream-json input line.
func input(message string) []byte {
	b, _ := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"role": "user", "content": message}})
	return append(b, '\n')
}

// ErrPrintTimeout means agy ended the turn at its --print-timeout (exit 3): the run's time was
// nearly up. The TurnResult holds what the turn did until then.
var ErrPrintTimeout = errors.New("agy: the turn was cut at its print timeout, the run's remaining time")

// Turn sends message as the turn name and waits for the turn to end. On ErrNoResult,
// ErrPrintTimeout or a *common.TurnError the TurnResult still holds what was parsed.
func (s *Session) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	t, err := s.turn(ctx, message)
	return t.result(name), err
}

// Close is a no-op: the session has no processes of its own.
func (*Session) Close() {}

func (s *Session) turn(ctx context.Context, message string) (turn, error) {
	if s.sb == nil {
		return turn{}, errors.New("agy: no sandbox")
	}
	p := newParser(&s.nextCmd, s.written)
	pt := printTimeout(ctx, s.now())
	raw, cut, res, execErr := common.RunTurn(ctx, s.sb, s.argv(pt), common.WorkDir(s.dir), input(message), p.line)

	tr, err := p.finish()
	tr.Raw, tr.Cut = raw, cut
	switch {
	case tr.conversationID == "":
	case common.ResumeID(tr.conversationID):
		s.id = tr.conversationID
	default:
		tr.resumeNote = common.ResumeNote("agy", tr.conversationID)
	}
	if tr.Model == "" {
		tr.Model = s.model
	}
	tr.reported = p.gotResult && p.gotTotal && tr.finishedReason != "print_timeout"
	switch {
	case p.gotResult && p.gotTotal:
		tr.usage = common.UsageDelta(tr.totalUsage, s.lastTotal, Usage.less, Usage.minus)
		s.lastTotal = tr.totalUsage
	default:
		tr.usage = p.steps // a cut stream: what its steps reported
		s.lastTotal = s.lastTotal.add(p.steps)
	}
	if pr, ok := s.prices[tr.Model]; ok && tr.Model != "" {
		// Each search_web step is a grounded search Google bills apart (WebSearch), a failed one
		// included: at least one query each (a step that ran several costs more). A model whose
		// price has no fee (0 included) is charged Google's highest (price.GoogleWebSearch).
		t := tr.usage.Tokens()
		t.Searches = int64(len(tr.Events.Searches))
		tr.CostUSD, tr.priced = pr.SearchFeeOr(price.GoogleWebSearch).Cost(t), true
	}
	// Read even when the turn's context ended (its time limit, or agy's print timeout just before
	// it): the version and the searches' results are still wanted, within postTurnTimeout.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTurnTimeout)
	tr.Version = s.version.Get(rctx, s.sb, []string{"agy", "--version"}, common.LastField) // "1.5.24"
	tr.note = s.readSearches(rctx, &tr, p.searchStep)
	cancel()

	if execErr != nil {
		return tr, errors.Join(fmt.Errorf("agy: running agy: %w", execErr), err) // what the parse said too
	}
	if res.ExitCode == 3 && (tr.finishedReason == "print_timeout" || (!p.gotResult && pt != "")) {
		return tr, fmt.Errorf("%w (exit 3): %s", ErrPrintTimeout, common.Tail(res.Stderr, 2000))
	}
	if errors.Is(err, ErrNoResult) {
		return tr, fmt.Errorf("%w (exit %d): %s", err, res.ExitCode, common.Tail(res.Stderr, 2000))
	}
	if err == nil && res.ExitCode != 0 {
		// A result that says it succeeded, from a run that didn't.
		return tr, &common.TurnError{Harness: "agy", Detail: fmt.Sprintf("agy exited %d: %s", res.ExitCode, common.Tail(res.Stderr, 2000))}
	}
	return tr, err
}
