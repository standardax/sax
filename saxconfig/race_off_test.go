//go:build !race

package saxconfig

// raceSlowdown scales the budget tests' time bounds: 1 without the race detector.
const raceSlowdown = 1
