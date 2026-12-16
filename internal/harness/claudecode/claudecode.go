// Package claudecode drives Claude Code inside an sax sandbox and turns its stream-json
// output into record events.
//
// Each turn runs
//
//	claude -p --output-format stream-json --verbose --dangerously-skip-permissions --model <model> [--mcp-config <path>] [--disallowedTools=WebSearch] [--resume <id>]
//
// in /work (or the directory WorkDir gives) with the message on stdin. --dangerously-skip-permissions is acceptable only because
// the sandbox is the boundary: Claude Code never runs on the host.
package claudecode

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

// turn is one turn's outcome: what the runner records (harness.TurnResult, its Usage this turn's
// tokens) and what the session keeps of Claude Code's own accounting.
//
// CostUSD is this turn's cost: Claude Code reports a resumed conversation's running total, so
// it's that total less the previous turn's. Usage is every model's tokens (a WebSearch's own model
// included): Claude Code's result reports each model's running total for a resumed conversation
// (modelUsage), so it's that total less the previous turn's; with no modelUsage, it's the result's
// own usage (the main model's, this turn's). Version is claude_code_version from system/init, else
// `claude --version`; Model the model system/init reports (an alias resolved); Events have At as
// wall-clock offsets from the turn's start (Turn and Source are set by the runner).
type turn struct {
	harness.TurnResult
	sessionID string
	totalCost float64 // total_cost_usd as reported
	// hasCost reports whether the turn's result said its cost (total_cost_usd): without it, a
	// turn that died before its result (a timeout, a crash, a cut stream) or an error result with
	// no total has a CostUSD of 0 that isn't what it spent.
	hasCost    bool
	totalUsage rec.Usage // the usage as reported
	// streamedUSD and streamedUsage are the usage the turn's assistant messages streamed, priced
	// (parser.streamedSpend); hasStreamed is false when nothing was streamed or it couldn't be
	// priced.
	streamedUSD   float64
	streamedUsage rec.Usage
	hasStreamed   bool
}

// result is the turn as the runner records it, for the turn name.
func (t *turn) result(name string) harness.TurnResult {
	out := t.TurnResult
	if !t.hasCost {
		// Claude Code says its cost only on its result line: without it, the turn is counted by
		// the usage it streamed, or its spend is unknown.
		if t.hasStreamed {
			out.CostUSD = t.streamedUSD
			if out.Usage == nil { // a result's own usage, when it came without a cost, is the fuller count
				u := t.streamedUsage
				out.Usage = &u
			}
			out.Streamed("claude-code", name)
		} else {
			out.Unreported("claude-code", name)
		}
	}
	return out
}

// Events are the turn's actions, each in the order the agent started them.
//
// Its fields, for this harness:
//   - Commands: Bash tool calls, with their output
//   - Edits: Write, Edit, MultiEdit, NotebookEdit (successful ones), paths as the agent gave them
//   - Fetches: WebFetch
//   - Searches: WebSearch, with the answer's text and the domains it names
//   - Skills: Skill
//   - Reads: Read, paths as the agent gave them
//   - ToolCalls: mcp__<server>__<tool>
//   - Narrations: the main conversation's text blocks (not subagents')
//   - Rejected: tool calls Claude Code refused: no such tool ("bash" for "Bash")
type Events = rec.Events

// execer is the part of a sandbox a session uses.
type execer = sandbox.Execer

// Session is one Claude Code conversation in a sandbox.
type Session struct {
	sb    execer
	model string
	// dir runs Claude Code in a folder (an absolute path in the sandbox) instead of /work ("" means
	// /work): a folder of a cloned repository the agent is to work in.
	dir string
	// mcpConfig gives each turn --mcp-config with it, when set: the run's MCP servers.
	mcpConfig string
	// noWebSearch turns Claude Code's own web search off (--disallowedTools=WebSearch): it drops
	// the WebSearch tool from the tools system/init lists. WebFetch, which goes through the proxy,
	// stays.
	noWebSearch bool
	id          string
	version     common.Version // `claude --version`, unless the stream said
	totalCost   float64
	nextCmd     int       // Command IDs, unique across the session's turns
	totalUsage  rec.Usage // the last turn's modelUsage total
	// prices prices a turn cut before its result by the usage it streamed (the run's price table);
	// nil leaves such a turn's spend unknown.
	prices map[string]price.Price
}

// New starts a session; nothing runs until the first Turn.
func New(sb sandbox.Execer, model string) *Session { return &Session{sb: sb, model: model} }

// SessionID is Claude Code's session ID once a turn has reported it.
func (s *Session) SessionID() string { return s.id }

// Turn sends message as the turn name and waits for the turn to end. On ErrNoResult or a
// *common.TurnError the TurnResult still holds what was parsed.
func (s *Session) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	t, err := s.turn(ctx, message)
	return t.result(name), err
}

// Close is a no-op: the session has no processes of its own.
func (*Session) Close() {}

func (s *Session) turn(ctx context.Context, message string) (turn, error) {
	argv := []string{"claude", "-p", "--output-format", "stream-json", "--verbose",
		"--dangerously-skip-permissions", "--model", s.model}
	if s.mcpConfig != "" {
		argv = append(argv, "--mcp-config", s.mcpConfig)
	}
	if s.noWebSearch {
		// The = form: --disallowedTools takes several values, and would read the next argument.
		argv = append(argv, "--disallowedTools=WebSearch")
	}
	if s.id != "" {
		argv = append(argv, "--resume", s.id)
	}
	p := newParser(&s.nextCmd)
	raw, cut, res, execErr := common.RunTurn(ctx, s.sb, argv, common.WorkDir(s.dir), []byte(message), p.line)

	tr, err := p.finish()
	tr.Raw, tr.Cut = raw, cut
	if !tr.hasCost {
		tr.streamedUSD, tr.streamedUsage, tr.hasStreamed = p.streamedSpend(s.prices)
		if tr.hasStreamed {
			// A resumed conversation's next result counts this turn in its running totals: what's
			// counted here isn't charged again then.
			s.totalCost += tr.streamedUSD
			if !p.gotModelUsage {
				s.totalUsage = s.totalUsage.Add(tr.streamedUsage)
			}
		}
	}
	if tr.sessionID != "" {
		s.id = tr.sessionID
	}
	switch {
	case !tr.hasCost || tr.totalCost == 0:
		// No total (no result, or an error result without one), or a total of 0: the running
		// total stays, so a later turn isn't charged the earlier turns' cost again.
	case tr.totalCost >= s.totalCost:
		tr.CostUSD = tr.totalCost - s.totalCost
		s.totalCost = tr.totalCost
	default:
		tr.CostUSD = tr.totalCost // not a running total after all
		s.totalCost = tr.totalCost
	}
	if p.gotModelUsage {
		u := common.UsageDelta(tr.totalUsage, s.totalUsage, lessUsage, minusUsage)
		tr.Usage = &u
		s.totalUsage = tr.totalUsage
	}
	if tr.Version == "" {
		// The turn's context may have expired (a timeout): the version is still read, bounded.
		vctx, vcancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		tr.Version = s.version.Get(vctx, s.sb, []string{"claude", "--version"}, common.FirstField) // "2.1.336 (Claude Code)"
		vcancel()
	} else {
		s.version.Set(tr.Version)
	}

	if execErr != nil {
		return tr, errors.Join(fmt.Errorf("claudecode: running claude: %w", execErr), err) // what the parse said too
	}
	if errors.Is(err, ErrNoResult) {
		return tr, fmt.Errorf("%w (exit %d): %s", ErrNoResult, res.ExitCode, common.Tail(res.Stderr, 2000))
	}
	return tr, err
}
