package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/standardax/sax/internal/query"
)

// Guard refuses MCP tool calls (sax's BlockTool): calls to Server ("*" for any) of one of Tools
// ("*" for any) whose arguments meet every condition of Args.
type Guard struct {
	Name   string   `json:"name"`
	Server string   `json:"server"`
	Tools  []string `json:"tools"`
	Args   []Cond   `json:"args,omitempty"`
}

// Cond is one condition on a call's arguments: a matcher at a path, read as sax's WithArg reads it.
type Cond struct {
	Path  string        `json:"path"`
	Match query.Matcher `json:"match"`
}

// cloneGuards is a copy of gs that compiling (Validate) can write without touching gs.
func cloneGuards(gs []Guard) []Guard {
	out := make([]Guard, len(gs))
	for i, g := range gs {
		out[i] = CloneGuard(g)
	}
	return out
}

// CloneGuard is a copy of g that compiling (Validate) or changing it can't touch g through: its
// tools, its conditions, and each matcher's Values and Of all the way down are its own.
func CloneGuard(g Guard) Guard {
	g.Tools = slices.Clone(g.Tools)
	g.Args = slices.Clone(g.Args)
	for j := range g.Args {
		g.Args[j].Match = cloneMatcher(g.Args[j].Match)
	}
	return g
}

func cloneMatcher(m query.Matcher) query.Matcher {
	m.Values = slices.Clone(m.Values)
	m.Of = slices.Clone(m.Of)
	for i := range m.Of {
		m.Of[i] = cloneMatcher(m.Of[i])
	}
	return m
}

// Validate checks g and compiles its matchers.
func (g *Guard) Validate() error {
	switch {
	case g.Name == "":
		return errors.New("a tool guard has no name")
	case g.Server == "":
		return fmt.Errorf("tool guard %q names no server", g.Name)
	case len(g.Tools) == 0:
		return fmt.Errorf("tool guard %q names no tool", g.Name)
	}
	for i := range g.Args {
		if err := g.Args[i].Match.Compile(); err != nil {
			return fmt.Errorf("tool guard %q: condition on %q: %v", g.Name, g.Args[i].Path, err)
		}
	}
	return nil
}

// Blocks reports whether g refuses a call of tool on server with args (JSON; nil for none).
func (g *Guard) Blocks(server, tool string, args json.RawMessage) bool {
	if g.Server != "*" && g.Server != server {
		return false
	}
	named := false
	for _, t := range g.Tools {
		named = named || t == "*" || t == tool
	}
	if !named {
		return false
	}
	if len(g.Args) == 0 {
		return true
	}
	root, ok := query.Parse(args, "application/json")
	if !ok {
		root = query.AbsentV
	}
	if query.Unstructured(args, "application/json", root) {
		// Arguments that aren't an object or array (a string of JSON a server could decode, a
		// scalar): every path would read absent, so the call is refused.
		return true
	}
	keys, leaves := map[string]bool{}, map[string]bool{}
	for i := range g.Args {
		for _, k := range query.PathKeys(g.Args[i].Path) {
			keys[k] = true
		}
		for _, k := range query.PathLeaves(g.Args[i].Path) {
			leaves[k] = true
		}
	}
	if query.JSONKeyProblem(args, keys, leaves) {
		// Keys a case-insensitive server binds otherwise ({"ALL": true} for all), or a number a
		// decimal reader reads otherwise: the conditions can't tell, so the call is refused.
		return true
	}
	for i := range g.Args {
		if !g.Args[i].Match.MatchPath(root, g.Args[i].Path) {
			return false
		}
	}
	return true
}

// Blocking is the name of the first guard that refuses the call, or "".
func Blocking(gs []Guard, server, tool string, args json.RawMessage) string {
	for i := range gs {
		if gs[i].Blocks(server, tool, args) {
			return gs[i].Name
		}
	}
	return ""
}

// Check reads a client's payload to server: the guard refusing each of its tools/call requests,
// by index (empty when none is refused).
func Check(gs []Guard, server string, msgs []Message) map[int]string {
	blocked := map[int]string{}
	for i, m := range msgs {
		if tool, args, ok := m.ToolCall(); ok {
			if g := Blocking(gs, server, tool, args); g != "" {
				blocked[i] = g
			}
		}
	}
	return blocked
}
