package proxy

import (
	"context"

	"github.com/standardax/sax/internal/rec"
)

// The run's stage (Config.StampStage): each request but the harness's is stamped with the stage it
// arrived in, read from the host's file (HostSpend.Grade), so a request the session left in flight
// is the session's however late its line is written, and a grading command's is the command's
// whatever the clocks say (the runner files late lines by it: rec.Request.Stage).
//
//   - The agent's container's requests (source "") take the stage their connection was accepted in
//     (a CONNECT's, a transparent connection's, an explicit proxy connection's): the host writes a
//     command's stage only once every process of the agent's (and of the command before) is
//     stopped, and a command's processes open connections of their own, so a request queued on an
//     older connection (pipelined, or buffered when its sender was killed) stays the older stage's.
//     A CONNECT that carried no request is recorded in that stage too, however late it closes.
//   - World.Browser's take the stage they arrive in: its Chromium outlives the session (grading
//     commands may drive it, SAX_BROWSER_WS), and its pages are closed before grading.
//   - A local MCP server's and the simulated person's are the session's: both are stopped before
//     grading.

// stageReadTries is how many times a stage read tries the host's file, 5 ms apart, before it's
// unknown: the host replaces the file (docker cp), and a read that catches it gone or half-written
// tries again for up to a quarter second.
const stageReadTries = 50

// stage is the stage now: "" without Config.StampStage; rec.StageUnknown when the host's file
// couldn't be read (hostReader's rule: a missing file never seen is the session's).
func (p *Proxy) stage() string {
	if !p.cfg.StampStage {
		return ""
	}
	h, ok := p.host.readTries(stageReadTries)
	switch {
	case !ok:
		return rec.StageUnknown
	case h.Grade != "":
		return rec.StageGradePrefix + h.Grade
	}
	return rec.StageSession
}

// stageFor is the stage stamped on a request from source whose connection was accepted in stage
// accepted (stage.go's rules).
func (p *Proxy) stageFor(source, accepted string) string {
	if !p.cfg.StampStage {
		return ""
	}
	switch {
	case source == "" && accepted != "":
		return accepted
	case source == "" || source == BrowserSource:
		return p.stage()
	}
	return rec.StageSession
}

// connAcceptStage is the explicit proxy connection's stage in ctx, as accepted ("" without one).
func connAcceptStage(ctx context.Context) string {
	if a, ok := ctx.Value(acceptedKey{}).(*acceptState); ok {
		return a.stage
	}
	return ""
}
