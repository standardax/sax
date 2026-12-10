//go:build !unix

package runner

import "errors"

// LockRunDir, without file locks, refuses: a run folder can't be claimed, so a second sax using it
// (a run, judge, pick or pick -reclassify, the stale sweep) couldn't be refused, as
// docs/author/pick-studies.md promises. Nothing that calls it builds off unix today; a port gives
// it a real claim first.
func LockRunDir(string) (func(), error) {
	return nil, errors.New("claiming a run folder needs file locks, which this host doesn't have")
}
