package runfiles

import (
	"slices"
	"strings"
)

// Skipped says whether a run folder's file (relative, slash-separated) is never uploaded: the
// proxy binary, the proxy's config and its list of passed tokens (both hold real values, and a
// finished run has removed them), a reference run's context, the MCP servers' and the person's
// folders, partial copies (.tmp, .incomplete), the run folder's lock and its run folder file
// (RunFolderFile), offline Exec's scratch copies, the live
// workspace and home,
// whose final state is snap/, a reference run's copy of playwright-core, and git object stores,
// which redaction can't read.
func Skipped(rel string) bool {
	first, _, _ := strings.Cut(rel, "/")
	switch {
	case first == "bin", first == "work", first == "home", strings.HasPrefix(first, ".exec-"):
		return true
	case rel == "proxy/proxy.json", rel == "proxy/out/passed-tokens.json", rel == "proxy/out/rotated-tokens.json", rel == ".sax-run.lock", rel == RunFolderFile, rel == ClaimFile:
		return true
	case first != "snap" && first != "start" && (strings.HasSuffix(rel, ".tmp") || strings.HasSuffix(rel, ".incomplete")):
		// A file being written, or what a copy cut short left of the proxy's record. Not in the
		// snapshots, where such a name is the agent's own file (redacted in place, never through
		// a temporary file).
		return true
	case rel == "sax-ref/context.json", first == "mcp", first == "person":
		// A reference run's context (Reset's State, the vars), the MCP servers' configuration
		// and the person's folder: a finished run removed them; never uploaded if one didn't.
		return true
	case rel == "sax-ref/node_modules" || strings.HasPrefix(rel, "sax-ref/node_modules/"):
		return true // the browser's playwright-core, copied for a reference run's sax-ref browser
	case gitObjects(rel):
		// Compressed, so redaction can't see a real value in them: a key the agent committed
		// would survive here. The snapshots' working trees are uploaded; their object stores aren't.
		return true
	}
	return false
}

// gitObjects reports whether rel is in a git object store: an objects folder anywhere inside a
// .git folder, so a submodule's (.git/modules/<name>/objects) as well as the repository's own, or
// inside a bare repository's folder (any name ending in .git: foo.git/objects). Only folders are
// read as git folders: a file named .git (a submodule's pointer to its git folder) or foo.git is
// an ordinary file.
func gitObjects(rel string) bool {
	parts := strings.Split(rel, "/")
	dirs := parts[:len(parts)-1]
	for i, p := range dirs {
		if strings.HasSuffix(p, ".git") && slices.Contains(dirs[i+1:], "objects") {
			return true
		}
	}
	return false
}
