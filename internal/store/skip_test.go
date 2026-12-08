package store

import "testing"

// What a run folder never uploads: real values, live folders, and git object stores (compressed,
// so redaction can't clean a key the agent committed).
func TestSkipped(t *testing.T) {
	for rel, want := range map[string]bool{
		"proxy/proxy.json":                               true,
		".sax-run":                                       true,
		".sax-run.lock":                                  true,
		"proxy/out/passed-tokens.json":                   true,
		"proxy/out/rotated-tokens.json":                  true,
		"proxy/out/requests.jsonl":                       false,
		"work/app.js":                                    true,
		"home/.bashrc":                                   true,
		"snap/work/app.js":                               false,
		"snap/work/.git/objects/ab/cdef0123":             true,
		"snap/work/.git/HEAD":                            false,
		"start/.git/objects/pack/pack-1.pack":            true,
		"record.json":                                    false,
		"snap/work/.git/modules/sub/objects/ab/cd":       true,
		"snap/work/.git/modules/a/b/objects/pack/p.pack": true,
		"snap/work/.git/worktrees/w/HEAD":                false,
		"snap/work/objects/a.txt":                        false,
		"snap/work/.git/modules/sub/HEAD":                false,
		"snap/work/vendor/foo.git/objects/ab/cd":         true, // a bare repository
		"snap/work/vendor/foo.git/HEAD":                  false,
		"snap/work/foo.gitx/objects/ab":                  false,
		"sax-ref/context.json":                           true,
		"sax-ref/run.sh":                                 false,
		"mcp/etc/relay.json":                             true,
		"person/job.json":                                true,
		"proxy/out/requests.jsonl.incomplete":            true,
		"snap/mcp/notes.txt":                             false,
		"snap/work/build.tmp":                            false, // the agent's own
		"start/notes.incomplete":                         false,
		"proxy/out/.requests.jsonl.123.tmp":              true,
		".sax-upload":                                    true,
		"snap/work/sub/.git":                             false, // a submodule's pointer file
		"snap/work/foo.git":                              false,
		".git":                                           false,
		"snap/work/.git/":                                false, // the folder form PutRun's walk asks
		"snap/work/.git/objects/":                        true,
		"snap/work/a.git/objects/":                       true,
		"snap/work/objects/x.git":                        false,
	} {
		if got := Skipped(rel); got != want {
			t.Errorf("Skipped(%q) = %v, want %v", rel, got, want)
		}
	}
}
