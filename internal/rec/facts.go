package rec

import "strings"

// What a run's incompleteness says when the test's config caused it: the words sax's driver
// writes when it won't send a turn whose template didn't render (sax's Drive).
const (
	TemplateUnrendered = "one of sax's template actions, unrendered"
	RenderingPrefix    = "rendering the "
)

// ConfigFault reports whether a record's Incomplete is the test config's own fault: a wording or
// follow-up that didn't render, or held one of sax's template actions unrendered.
func ConfigFault(incomplete string) bool {
	return strings.Contains(incomplete, TemplateUnrendered) || strings.HasPrefix(incomplete, RenderingPrefix)
}
