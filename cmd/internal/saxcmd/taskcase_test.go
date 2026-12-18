package saxcmd

import "github.com/standardax/sax"

// taskCase is one task as a case, with no deciding assertion.
func (c *Config) taskCase(t Task, dir, suiteDir, mode string) sax.Case {
	return c.taskCaseWithAssert(t, dir, suiteDir, mode, "")
}
