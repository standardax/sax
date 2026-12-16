// Package codex drives OpenAI's Codex CLI inside a sax sandbox and turns its `codex exec
// --json` event stream into record events.
//
// Each turn runs
//
//	codex exec --json --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox --cd <dir> [--model <model>] [-c web_search="disabled"] [resume <thread id>] -
//
// in /work (or the directory WorkDir gives) with the message on stdin ("-" is the prompt
// argument that says so). --dangerously-bypass-approvals-and-sandbox turns off Codex's approvals
// and its own sandbox; that's acceptable only because sax's Docker sandbox is the boundary:
// Codex never runs on the host. --skip-git-repo-check lets it run in a workspace that isn't a git
// repository. Codex authenticates with the key in ~/.codex/auth.json (a placeholder
// the proxy swaps on api.openai.com, written there by writeKey), never CODEX_API_KEY in the
// agent's environment; the session sets no environment of its own.
package codex

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// turn is one turn's outcome: what the runner records (harness.TurnResult) and what the session
// keeps of Codex's own accounting.
//
// Reply is the turn's last agent message. CostUSD is this turn's cost, computed from its usage
// with the session's price table (Prices): Codex reports tokens, never a cost, so with no price for
// the model it's 0. Version is `codex --version` in the sandbox ("0.173.0"). Model is the model the
// session asked for, or the one Codex rerouted to; with none asked for, the one Codex's session
// file records (CodexHome), else "". Events have At as wall-clock offsets from the turn's start
// (Turn and Source are set by the runner).
type turn struct {
	harness.TurnResult
	sessionID string // Codex's thread ID (thread.started), the ID `codex exec resume` takes
	// usage is this turn's tokens. Codex reports the thread's running total at turn.completed
	// (a resumed thread's total includes its earlier turns), so it's that total less the
	// previous turn's. totalUsage is the total as reported.
	usage, totalUsage Usage
	hasUsage          bool // turn.completed reported usage
	// streamed: turn.completed never came, and usage is what the rollout's token counts gave for
	// the turn (lastTokenTotal less the previous turn's total).
	streamed bool
	priced   bool // the price table had Model, so CostUSD is a cost and not just 0
	// modelNote says why Model couldn't be read from Codex's session files, when it couldn't.
	modelNote string
	// rolloutNote says why the turn's web reads come from the stream alone, when Codex's
	// rollout couldn't be read (Rollouts).
	rolloutNote string
	// resumeNote says the turn's session ID wasn't one to resume (common.ResumeID).
	resumeNote string
	web        []webRef // the stream's web_search items' events
}

// tokens is the turn's usage for the record, nil when turn.completed reported none (a turn that
// never finished has none, not 0 tokens).
func (t *turn) tokens() *rec.Usage {
	if !t.hasUsage && !t.streamed {
		return nil
	}
	u := t.usage
	return &rec.Usage{Input: u.InputTokens, Cached: u.CachedInputTokens, CacheWrite: u.CacheWriteInputTokens,
		Output: u.OutputTokens, Reasoning: u.ReasoningOutputTokens}
}

// result is the turn as the runner records it, for the turn name, with its notes. Codex reports
// tokens, not dollars.
func (t *turn) result(name string) harness.TurnResult {
	out := t.TurnResult
	out.Usage = t.tokens()
	if t.rolloutNote != "" {
		out.Once(t.rolloutNote)
	}
	if t.resumeNote != "" {
		out.Notes = append(out.Notes, t.resumeNote)
	}
	if t.modelNote != "" {
		out.Once("codex: the model Codex used is unknown: " + t.modelNote)
	}
	if !t.priced {
		out.NoPrice(t.Model)
	}
	switch {
	case t.hasUsage:
	case t.streamed && t.priced:
		// Codex reports a turn's tokens only at turn.completed: without them, the turn is counted
		// by the token counts its rollout streamed.
		out.Streamed("codex", name)
	default:
		out.Unreported("codex", name)
	}
	return out
}

// Usage is token usage as Codex reports it. InputTokens includes CachedInputTokens and
// CacheWriteInputTokens, and OutputTokens includes ReasoningOutputTokens (the Responses API's accounting).
type Usage struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
}

// less reports whether u is below prev in any field: not a running total that includes prev.
// postTurnTimeout bounds what a session reads after a turn ends (the rollout), which it reads
// even when the turn's own context is done.
const postTurnTimeout = 30 * time.Second

func (u Usage) less(prev Usage) bool {
	return u.InputTokens < prev.InputTokens || u.CachedInputTokens < prev.CachedInputTokens ||
		u.CacheWriteInputTokens < prev.CacheWriteInputTokens || u.OutputTokens < prev.OutputTokens ||
		u.ReasoningOutputTokens < prev.ReasoningOutputTokens
}

func (u Usage) minus(prev Usage) Usage {
	return Usage{
		InputTokens:           u.InputTokens - prev.InputTokens,
		CachedInputTokens:     u.CachedInputTokens - prev.CachedInputTokens,
		CacheWriteInputTokens: u.CacheWriteInputTokens - prev.CacheWriteInputTokens,
		OutputTokens:          u.OutputTokens - prev.OutputTokens,
		ReasoningOutputTokens: u.ReasoningOutputTokens - prev.ReasoningOutputTokens,
	}
}

// tokens is u in the price table's accounting (both count cached input and cache writes in input,
// and reasoning in output).
func (u Usage) tokens() price.Tokens {
	return price.Tokens{Input: u.InputTokens, Cached: u.CachedInputTokens, CacheWrite: u.CacheWriteInputTokens, Output: u.OutputTokens}
}

// Events are the turn's actions, each in the order the agent started them.
//
// Its fields, for this harness:
//   - Commands: command_execution items, with output and exit codes
//   - Edits: file_change items that applied, one per path, relative to /work
//   - Fetches: web_search items that opened a page (open_page, find_in_page)
//   - Searches: web_search items that searched
//   - Skills: none: Codex has no skill tool sax sees
//   - Reads: none: Codex reads files with shell commands
//   - ToolCalls: mcp_tool_call items
//   - Narrations: agent_message items, the reply's included
//   - Rejected: none: Codex reports no refused tool calls
type Events = rec.Events

// execer is the part of a sandbox a session uses.
type execer = sandbox.Execer

// Session is one Codex thread in a sandbox.
type Session struct {
	sb    execer
	model string
	// dir runs Codex in a folder (an absolute path in the sandbox) instead of /work ("" means
	// /work): a folder of a cloned repository the agent is to work in. Edit paths stay relative to
	// /work.
	dir string
	// prices is the price table, by model name (the model the turn used: asked for, rerouted to,
	// or read from the session files), that CostUSD is computed from. Codex reports no cost: with
	// none, CostUSD is 0 and Usage carries the tokens (the runner gives it sax's built-in table,
	// price.Table).
	prices map[string]price.Price
	// home is a host directory holding $CODEX_HOME's files, for the rollout (the model Codex
	// used, its web reads) when the session has no Rollouts (tests).
	home      string
	copyOut   sandbox.Copier // Rollouts
	agentHome string
	seenTurns map[string]bool   // the rollout's turns already read
	refs      map[string]string // the web tool's refs (turn0search3) to their URLs, across turns
	id        string
	version   common.Version // `codex --version`: the event stream doesn't carry it
	lastTotal Usage
	nextCmd   int // Command IDs, unique across the session's turns

	// noWebSearch turns Codex's own web search off: -c web_search="disabled" (Codex 0.173's
	// setting, one of disabled, cached, indexed or live; the default offers the model its web.run
	// tool).
	noWebSearch bool
}

// New starts a session; nothing runs until the first Turn. An empty model leaves the choice to
// Codex's configuration.
func New(sb sandbox.Execer, model string) *Session {
	return &Session{sb: sb, model: model, seenTurns: map[string]bool{}, refs: map[string]string{}}
}

// SessionID is Codex's thread ID once a turn has reported it.
func (s *Session) SessionID() string { return s.id }

// argv is the command line for the next turn.
func (s *Session) argv() []string {
	argv := []string{"codex", "exec", "--json", "--skip-git-repo-check",
		"--dangerously-bypass-approvals-and-sandbox", "--cd", common.WorkDir(s.dir)}
	if s.model != "" {
		argv = append(argv, "--model", s.model)
	}
	if s.noWebSearch {
		argv = append(argv, "-c", `web_search="disabled"`)
	}
	if s.id != "" {
		argv = append(argv, "resume", s.id)
	}
	return append(argv, "-")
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
		return turn{}, errors.New("codex: no sandbox")
	}
	p := newParser(&s.nextCmd)
	raw, cut, res, execErr := common.RunTurn(ctx, s.sb, s.argv(), common.WorkDir(s.dir), []byte(message), p.line)

	tr, err := p.finish()
	tr.Raw, tr.Cut = raw, cut
	switch {
	case tr.sessionID == "":
	case common.ResumeID(tr.sessionID):
		s.id = tr.sessionID
	default:
		tr.resumeNote = common.ResumeNote("codex", tr.sessionID)
	}
	if tr.Model == "" {
		tr.Model = s.model
	}
	if (s.copyOut != nil || s.home != "") && s.id != "" {
		// The rollout: the turn's web reads in full, and the model when none was asked for. Read
		// even when the turn's context ended (its time limit): the turn's events and its model
		// (for its price) are still wanted, within postTurnTimeout.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTurnTimeout)
		b, rerr := s.readRollout(rctx)
		cancel()
		switch {
		case rerr != nil:
			if len(tr.web) > 0 {
				tr.rolloutNote = "codex: the turn's web reads are the stream's alone (no results, no pages it named by reference): " + rerr.Error()
			}
			if tr.Model == "" {
				tr.modelNote = rerr.Error()
			}
		default:
			if total, ok := lastTokenTotal(b); ok && !tr.hasUsage {
				// A turn cut before turn.completed: what its model calls streamed.
				if u := common.UsageDelta(total, s.lastTotal, Usage.less, Usage.minus); u != (Usage{}) {
					tr.usage, tr.streamed = u, true
					s.lastTotal = total
				}
			}
			enrichWeb(&tr, rolloutWeb(b, s.seenTurns), s.refs)
			if tr.Model == "" {
				if tr.Model = lastTurnModel(b); tr.Model == "" {
					tr.modelNote = fmt.Sprintf("Codex's session file for thread %s records no model", s.id)
				}
			}
		}
	}
	sortWeb(&tr.Events)
	if tr.hasUsage {
		tr.usage = common.UsageDelta(tr.totalUsage, s.lastTotal, Usage.less, Usage.minus)
		s.lastTotal = tr.totalUsage
	}
	if pr, ok := s.prices[tr.Model]; ok && tr.Model != "" {
		// Each search action is a web search call OpenAI bills apart (WebSearch, else OpenAI's highest
		// fee: Codex always searches with OpenAI's tool); its page opens are Fetches, not billed.
		// Counted after the rollout, which can add searches the stream lacked.
		t := tr.usage.tokens()
		t.Searches = int64(len(tr.Events.Searches))
		tr.CostUSD, tr.priced = pr.SearchFeeOr(price.OpenAIWebSearch).Cost(t), true
	}
	vctx, vcancel := context.WithTimeout(context.WithoutCancel(ctx), postTurnTimeout)        // the turn's may have expired
	tr.Version = s.version.Get(vctx, s.sb, []string{"codex", "--version"}, common.LastField) // "codex-cli 0.173.0"
	vcancel()

	if execErr != nil {
		return tr, errors.Join(fmt.Errorf("codex: running codex: %w", execErr), err) // what the parse said too
	}
	if errors.Is(err, ErrNoResult) {
		return tr, fmt.Errorf("%w (exit %d): %s", ErrNoResult, res.ExitCode, common.Tail(res.Stderr, 2000))
	}
	if err == nil && res.ExitCode != 0 { // a turn that ended, then a CLI that failed: as the other drivers
		return tr, &common.TurnError{Harness: "codex", Detail: fmt.Sprintf("codex exited %d: %s", res.ExitCode, common.Tail(res.Stderr, 2000))}
	}
	return tr, err
}
