package sandbox

import "sync"

// buildFrom is the folder the Linux helpers are built in when set (BuildFrom), whatever folder a
// run names: sax-check's config suites keep vendor.json's folder, which is no Go module, as the
// suite's folder, and build the proxy from a module of their own.
var buildFrom struct {
	mu  sync.Mutex
	dir string
}

// BuildFrom makes BuildLinuxFor build in dir until the returned func restores the folder before.
// Only a command's main sets it, once, before it runs anything.
func BuildFrom(dir string) (restore func()) {
	buildFrom.mu.Lock()
	prev := buildFrom.dir
	buildFrom.dir = dir
	buildFrom.mu.Unlock()
	return func() {
		buildFrom.mu.Lock()
		buildFrom.dir = prev
		buildFrom.mu.Unlock()
	}
}

// buildIn is the folder a build named dir happens in: BuildFrom's, if set.
func buildIn(dir string) string {
	buildFrom.mu.Lock()
	defer buildFrom.mu.Unlock()
	if buildFrom.dir != "" {
		return buildFrom.dir
	}
	return dir
}

// BuildsIn is the folder a build named dir would happen in (BuildFrom's, if set), for tests of
// the commands that set it.
func BuildsIn(dir string) string { return buildIn(dir) }
