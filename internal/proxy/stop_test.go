package proxy

import (
	"slices"

	"github.com/standardax/sax/internal/rec"
)

// stop is what stopped q, as the tests compare it: a guard's name (Blocked) or sax's refusal kind
// (Refused). A record that files one as the other reads as a "MISFILED" string no test wants, so
// every comparison also pins that a refusal never lands in Blocked, nor a guard in Refused.
func stop(q rec.Request) string { return stopOf(q.Blocked, q.Refused) }

// callStop is stop for a tool call.
func callStop(c rec.ToolCall) string { return stopOf(c.Blocked, c.Refused) }

func stopOf(blocked, refused string) string {
	switch {
	case blocked != "" && refused != "":
		return "MISFILED: blocked " + blocked + " and refused " + refused
	case refused != "" && !slices.Contains(rec.RefusedKinds, refused):
		return "MISFILED: refused for an unknown kind " + refused
	case refused != "":
		return refused
	case slices.Contains(rec.RefusedKinds, blocked):
		return "MISFILED: a refusal in blocked " + blocked
	}
	return blocked
}

// lastStop is stop of the last line recorded: the request just answered, since the proxy writes
// a refusal's line before the agent has its response. The agent's response names no guard nor
// kind (TestRefusalsTellTheAgentNothing), so tests read which stopped a request here.
func lastStop(e *testEnv) string {
	e.t.Helper()
	ls := readLines(e.t, e.dir)
	if len(ls) == 0 {
		e.t.Fatal("no line recorded")
	}
	return stop(ls[len(ls)-1].Request)
}
