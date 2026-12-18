package brief

// CLI is a vendor CLI's --help tree, read in the sandbox (never on the host).
type CLI struct {
	// Spec is what was installed: npm:<package> or image:<ref>; Bin the command run.
	Spec string `json:"spec"`
	Bin  string `json:"bin"`
	// Commands are the help texts read, breadth-first.
	Commands []Command `json:"commands"`
	// Skipped are commands not run (update, uninstall and the like), and Notes why the walk
	// stopped or what failed.
	Skipped []string `json:"skipped"`
	Notes   []string `json:"notes"`
}

// Command is one command's help.
type Command struct {
	Path []string `json:"path"` // the subcommands after Bin
	Exit int      `json:"exit"`
	Help string   `json:"help"` // stdout and stderr, capped
	Subs []string `json:"subcommands"`
}
