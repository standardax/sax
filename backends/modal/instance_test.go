package modal

import "github.com/standardax/sax/internal/sandbox"

// Modal's instance is a whole sandbox.Instance: it stops the agent's leftover processes, stops
// its proxy gracefully, shares the vendor cap with it, and counts and leaves out files it copies.
var _ sandbox.Instance = (*instance)(nil)
