package sax

import (
	"strconv"

	"github.com/standardax/sax/internal/runner"
)

// Driver runs one session. It never judges.
type Driver struct {
	h       runner.Handle
	wording Wording
	creds   []Credential // the world's, for the wording's {{env}}
	browser string       // World.Browser's websocket, for {{browser}} ("" for none)
	// services are World.Services' addresses, for {{service "name"}}
	services map[string]string
	suite    *Suite
	judge    *judgeEngine // the run's, for a judged assertion Drive branches on
	// nowFn, when set (saxtest.Drive), is the record so far in place of the handle's.
	nowFn func() *Record
}

// Harness identifies the agent in a run.
type Harness struct {
	Name    string // "claude-code", "codex", "agy", "opencode", "pi", "cursor", "chat"
	Version string
	Model   string
	// KeepsCwd: its shell keeps its working directory from one command to the next (Claude
	// Code's); other harnesses run each command in a fresh one.
	KeepsCwd bool
	// FetchStatusUnknown: it reports no status for a page its web tool read (Codex's), so a
	// fetch with status 0 may still have read the page.
	FetchStatusUnknown bool
}

// StartOption configures Start.
type StartOption func(*startConfig)

type startConfig struct {
	vars  map[string]any
	creds []Credential
}

// Vars are values for the wording's template, also readable with Record.Var and sax-ref var.
func Vars(v map[string]any) StartOption { return func(c *startConfig) { c.vars = v } }

// Give makes credentials declared in the world available from the first turn.
func Give(cs ...Credential) StartOption {
	return func(c *startConfig) { c.creds = append(c.creds, cs...) }
}

// Session is the agent's conversation while Drive runs.
type Session struct{ d *Driver }

// TurnOption configures a turn.
type TurnOption func(*turnConfig)

type turnConfig struct{ name string }

// Named names a turn for Check (r.Turn("cancel")) and for its Reference script (cancel.sh).
func Named(name string) TurnOption { return func(c *turnConfig) { c.name = name } }

// PersonaOption configures Session.PersonaReply.
type PersonaOption func(*personaConfig)

type personaConfig struct{ maxTokens int }

// PersonaMaxTokens bounds the simulated user's message (default 1024 tokens).
func PersonaMaxTokens(n int) PersonaOption { return func(c *personaConfig) { c.maxTokens = n } }

// Reply is one agent turn. The zero Reply is a turn that didn't happen: sets filtered by
// Since, In or Within it are empty, Before it is everything, and assertions about it don't hold.
type Reply struct {
	Name string // "start", a Named name, or "2", "3"...
	N    int
	Text string

	rec   *Record // the record it came from, when it came from one
	label string  // how assertions name it: `the turn "cancel"`, "the final turn"
}

// what names the turn in descriptions.
func (r Reply) what() string {
	if r.label != "" {
		return r.label
	}
	return "the turn " + strconv.Quote(r.Name)
}

// Happened reports whether the turn took place.
func (r Reply) Happened() bool { return r.N > 0 }

// Moment is a point in a session, for Since and Before: a Reply, or a set's AtFirst.
type Moment interface{ moment() }

func (Reply) moment() {}
