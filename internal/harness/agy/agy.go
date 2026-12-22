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
// to the agent's home for it. A model agy's list lacks with an API key (Gemini Helium) goes as a
// model URL and an effort instead (modelArgs). The image turns agy's auto-update off (AGY_CLI_DISABLE_AUTO_UPDATE).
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
	"sync/atomic"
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

// heliumAPI is Gemini Helium's name in the Gemini API. agy lists it only for a Google sign-in: with
// GEMINI_API_KEY (as sax runs it), `--model gemini-helium-medium` is refused as unknown (1.5.24
// through 1.6.2), and its model URL is taken.
const heliumAPI = "gemini-helium"

// modelArgs are the flags that choose model: --model, or for Helium its model URL with its thinking
// level as --effort. Helium named without a level gets high, the Gemini API's default for it: with
// no --effort agy sends a thinking budget in place of a level.
func modelArgs(model string) []string {
	if model == "" {
		return nil
	}
	if APIModel(model) != heliumAPI {
		return []string{"--model", model}
	}
	level := strings.TrimPrefix(strings.TrimPrefix(model, heliumAPI), "-")
	if level == "" {
		level = "high"
	}
	return []string{"--model", modelURL(heliumAPI), "--effort", level}
}

// modelURL is agy's name for a Gemini API model outside its own list.
func modelURL(apiModel string) string { return "gemini-api://" + apiModel }

// turn is one turn's outcome: what the runner records (harness.TurnResult) and what the session
// keeps of agy's own accounting.
//
// Reply is the turn's last agent response when the result's response (which joins them all) ends
// with it, else the result's response, else the last agent response's text so far. CostUSD is this
// turn's cost, computed from its usage with the session's price table (Prices): agy reports
// tokens, never a cost, so with no price for the model it's 0. Version is `agy --version` in the
// sandbox ("1.5.24"); Model the model the init event names, else the one asked for (the one asked for
// too when the event names its model URL, which has no price and no thinking level). Events have At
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
	// reported says agy reported the turn's total: a result with usage. At agy's own print timeout
	// (one sax set) it counts only when the turn's usage isn't zero: the result then sums every
	// finished step, and only a model call in flight at the cut can be missing (printTimeoutNote).
	// Without it, usage is what the steps reported (a cut stream), and the step in flight isn't in it.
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
	switch {
	case !t.reported && t.priced && out.Usage != nil:
		// The turn's total never came: it's counted by the usage its steps streamed.
		out.Streamed("agy", name)
	case !t.reported:
		out.Unreported("agy", name)
	case t.finishedReason == "print_timeout":
		out.Notes = append(out.Notes, printTimeoutNote(name))
	}
	return out
}

// printTimeoutNote is the run's note about a turn agy cut at its print timeout with its spend
// reported: a model call in flight at the cut may not be in it.
func printTimeoutNote(turn string) string {
	return fmt.Sprintf("agy: turn %s was cut at its print timeout: a model call in flight then may not be in its usage", turn)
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
	sb    sandbox.Execer
	model string
	// dir runs agy in a folder (an absolute path in the sandbox) instead of /work ("" means /work):
	// a folder of a cloned repository the agent is to work in. Edit paths stay relative to /work.
	dir string
	// prices is the price table, by model name, that CostUSD is computed from. agy reports no
	// cost: with none, CostUSD is 0 and Usage carries the tokens (the runner gives it sax's
	// built-in table, price.Table).
	prices    map[string]price.Price
	now       func() time.Time
	id        string
	version   common.Version // `agy --version`: the stream doesn't carry it
	lastTotal Usage
	nextCmd   int             // Command IDs, unique across the session's turns
	written   map[string]bool // paths the session has written, so a later whole-file write is a modify
	copyOut   sandbox.Copier  // Transcripts
	home      string
	// providerRefused (harness.SessionEnv.ProviderRefused) and killProcs (the sandbox's
	// KillProcesses) end a turn whose first model call its provider refused (providerCut);
	// checkEvery is how long the check waits for the proxy's line between its tries.
	providerRefused func(ctx context.Context, since time.Time) int
	killProcs       func(ctx context.Context) error
	checkEvery      time.Duration
	// deadline (harness.SessionEnv.Deadline) is the run's time limit now, which --print-timeout is
	// set from (the turn's context's deadline is the most it can be extended to); providerWait
	// (SessionEnv.ProviderWait) how long the proxy held agy's model calls for their provider since
	// a time: a print-timeout cut of a turn it held long is the provider's.
	deadline     func(ctx context.Context) (time.Time, bool)
	providerWait func(ctx context.Context, since time.Time) time.Duration
}

// providerHeldMin is how long the proxy must have held a turn's model calls through their
// provider's refusals for agy's print-timeout cut of that turn to be the provider's: the limit was
// set when the turn began, so the wait came out of the agent's time.
const providerHeldMin = 30 * time.Second

// New starts a session; nothing runs until the first Turn. An empty model leaves the choice to
// agy.
func New(sb sandbox.Execer, model string) *Session {
	return &Session{sb: sb, model: model, now: time.Now, written: map[string]bool{}}
}

// ConversationID is agy's conversation once a turn has reported it.
func (s *Session) ConversationID() string { return s.id }

// argv is the command line for the next turn; printTimeout "" gives agy no limit.
func (s *Session) argv(printTimeout string) []string {
	argv := append([]string{"agy"}, modelArgs(s.model)...)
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

// printTimeout is the time agy may take: until the run's time limit (the session's deadline, else
// ctx's), less a margin (a tenth of what's left, at most 15s) so agy can end the turn and print it
// before the run is cut; "" without a deadline.
func (s *Session) printTimeout(ctx context.Context, now time.Time) string {
	dl, ok := ctx.Deadline()
	if s.deadline != nil {
		dl, ok = s.deadline(ctx)
	}
	return printTimeout(dl, ok, now)
}

// printTimeout is the print timeout for a deadline dl (none unless ok).
func printTimeout(dl time.Time, ok bool, now time.Time) string {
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

// ErrPrintTimeout means agy ended the turn at its --print-timeout (a result saying so, or exit 3
// with agy's own message and no result): the run's time was
// nearly up. The TurnResult holds what the turn did until then.
// It wraps harness.ErrTimeLimit.
var ErrPrintTimeout = fmt.Errorf("agy: the turn was cut at its print timeout, the run's remaining time: %w", harness.ErrTimeLimit)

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
	began := s.now()
	pt := s.printTimeout(ctx, began)
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	stopCheck, refusedWith := s.watchProvider(ctx, p, cancelRun)
	raw, cut, res, execErr := common.RunTurn(runCtx, s.sb, s.argv(pt), common.WorkDir(s.dir), input(message), p.line)
	stopCheck()

	tr, err := p.finish()
	// The provider refused the turn's first model call and the check ended agy: no step of the
	// model's ran, and every model call was refused, so the turn spent nothing (a known $0).
	if st := refusedWith(); st != 0 && ctx.Err() == nil && !p.gotResult && !p.active.Load() {
		return s.providerCut(ctx, tr, raw, cut, st)
	}
	tr.Raw, tr.Cut = raw, cut
	switch {
	case tr.conversationID == "":
	case common.ResumeID(tr.conversationID):
		s.id = tr.conversationID
	default:
		tr.resumeNote = common.ResumeNote("agy", tr.conversationID)
	}
	if tr.Model == "" || tr.Model == modelURL(APIModel(s.model)) {
		tr.Model = s.model
	}
	switch {
	case p.gotResult && p.gotTotal:
		tr.usage = common.UsageDelta(tr.totalUsage, s.lastTotal, Usage.less, Usage.minus)
		s.lastTotal = tr.totalUsage
	default:
		tr.usage = p.steps // a cut stream: what its steps reported
		s.lastTotal = s.lastTotal.add(p.steps)
	}
	tr.reported = p.gotResult && p.gotTotal
	if p.failed != "" {
		// A failed turn's (a provider's 429) total must cover every step it reported: less isn't
		// a total, and the turn's spend is unknown rather than partial.
		tr.reported = tr.reported && !tr.usage.less(p.steps)
	}
	if tr.finishedReason == "print_timeout" {
		// Only a print timeout sax set, with usage the turn reported: never a known $0 (a zero
		// usage is counted as streamed, or unreported, below).
		// The result must hold every finished step's usage, as agy's do (a live run's equals the
		// steps' sum): less than the steps reported isn't a total.
		tr.reported = tr.reported && pt != "" && tr.usage != (Usage{}) && !tr.usage.less(p.steps)
	}
	if !tr.reported && p.steps.Tokens() != (price.Tokens{}) && tr.usage.less(p.steps) {
		// A total short of what the steps streamed isn't the turn's: it's counted by the steps, and
		// the session's running total moves by them.
		s.lastTotal = s.lastTotal.minus(tr.usage).add(p.steps)
		tr.usage = p.steps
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
	// agy's print timeout: a result saying so, whatever the exit code (agy may exit 0 with status
	// SUCCESS), or exit 3 with no result. Only one sax set is the run's time limit.
	if pt != "" && (tr.finishedReason == "print_timeout" ||
		res.ExitCode == 3 && !p.gotResult && strings.Contains(strings.ToLower(string(res.Stderr)), "print timeout")) {
		if s.providerWait != nil {
			// The proxy held this turn's model calls for their provider long enough that the cut
			// came out of the agent's time: the provider's, as a refused turn is.
			wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTurnTimeout)
			held := s.providerWait(wctx, began)
			cancel()
			if held >= providerHeldMin {
				return tr, &common.TurnError{Harness: "agy", ProviderHeld: true, Detail: fmt.Sprintf(
					"the model provider refused agy's model calls (status 429 or 503, a rate limit or its capacity) and sax held them %s during the turn; agy's own time limit, set when the turn began, then ended it (exit %d)",
					held.Round(time.Second), res.ExitCode)}
			}
		}
		e := fmt.Errorf("%w (exit %d)", ErrPrintTimeout, res.ExitCode)
		if detail := common.Tail(res.Stderr, 2000); detail != "" {
			e = fmt.Errorf("%w: %s", e, detail)
		} else if err != nil && !errors.Is(err, ErrNoResult) {
			e = fmt.Errorf("%w: %v", e, err)
		}
		return tr, e
	}
	if tr.finishedReason == "print_timeout" && err == nil {
		// A cut sax didn't ask for is no finished turn, whatever its status says.
		return tr, &common.TurnError{Harness: "agy", Detail: "agy ended the turn at a print timeout sax didn't set"}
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

// The provider's refusal at a turn's start.
//
// agy retries a model call its provider refused (Gemini's 429 RESOURCE_EXHAUSTED) on its own,
// about 9 times over 2 minutes, before it fails the turn, and its stream shows each try only as an
// error_message step with no detail. The proxy's record has each refusal as it happens, so at the
// turn's first error_message step before the model answered anything, the check reads it
// (ProviderRefused): when the last of agy's model calls was refused 429 or 529, it stops agy in
// the sandbox and ends the turn as the provider's rate limit, as the runner reads a failed turn
// (common.ProviderLimited). Any other failure (a 403, a call the model answered) is left to agy.

// checkTries is how many times the check reads the proxy's record for one error_message step:
// the proxy writes a request's line when its response ends, so the line can lag the step.
const checkTries = 3

// watchProvider starts the provider check for one turn, when the session has one: it returns a
// stop, which waits for the check to end (call it once the turn's command returned), and the
// status the check ended agy on (0 when it didn't).
func (s *Session) watchProvider(ctx context.Context, p *parser, cancelRun context.CancelFunc) (stop func(), refusedWith func() int) {
	var status atomic.Int32
	if s.providerRefused == nil {
		return func() {}, func() int { return 0 }
	}
	every := s.checkEvery
	if every <= 0 {
		every = 500 * time.Millisecond
	}
	since := s.now()
	p.errorSteps = make(chan struct{}, 1)
	checkCtx, cancelCheck := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-checkCtx.Done():
				return
			case <-p.errorSteps:
			}
			for try := 0; try < checkTries; try++ {
				if try > 0 {
					t := time.NewTimer(every)
					select {
					case <-checkCtx.Done():
						t.Stop()
						return
					case <-t.C:
					}
				}
				if p.active.Load() {
					return // the model answered: whatever failed, it isn't the turn's start
				}
				if st := s.providerRefused(checkCtx, since); st == 429 || st == 529 || st == 503 {
					if p.active.Load() {
						return
					}
					status.Store(int32(st))
					if s.killProcs != nil {
						kctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
						_ = s.killProcs(kctx) // agy, before its next try; the cancel below ends the exec either way
						cancel()
					}
					cancelRun()
					return
				}
			}
		}
	}()
	return func() { cancelCheck(); <-done }, func() int { return int(status.Load()) }
}

// providerCut is the turn the provider check ended: a failed turn worded as the provider's
// rate limit, with no spend (no model step ran; every model call was refused).
func (s *Session) providerCut(ctx context.Context, tr turn, raw []byte, cut string, status int) (turn, error) {
	tr.Raw, tr.Cut = raw, cut
	if tr.Model == "" || tr.Model == modelURL(APIModel(s.model)) {
		tr.Model = s.model
	}
	if tr.conversationID != "" && common.ResumeID(tr.conversationID) {
		s.id = tr.conversationID
	}
	tr.usage, tr.reported = Usage{}, true
	if _, ok := s.prices[tr.Model]; ok && tr.Model != "" {
		tr.priced = true
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTurnTimeout)
	tr.Version = s.version.Get(rctx, s.sb, []string{"agy", "--version"}, common.LastField)
	cancel()
	what := "429, a rate limit or quota"
	switch status {
	case 529:
		what = "529, its capacity (a rate limit of its own)"
	case 503:
		what = "503, its capacity (a rate limit of its own)"
	}
	return tr, &common.TurnError{Harness: "agy", Detail: fmt.Sprintf(
		"the model provider refused the turn's first model call (status %s); sax ended agy's own retries", what)}
}
