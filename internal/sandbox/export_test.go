package sandbox

import "context"

// TraceEndpoint is where the host's gVisor process trace arrives ("" when the run's containers
// aren't traced): for the conformance suite's check that the agent's container has nothing there.
func TraceEndpoint(ctx context.Context) string {
	rt, err := dockerRuntime(ctx)
	if err != nil || !rt.GVisor {
		return ""
	}
	e, _ := gvTraceProbe(ctx, rt)
	return e
}
