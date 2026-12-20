//go:build race

package saxconfig

// raceSlowdown scales the budget tests' time bounds: the race detector runs this code many times
// slower.
const raceSlowdown = 20
