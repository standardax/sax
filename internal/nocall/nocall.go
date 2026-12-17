// Package nocall tells a task's wording that says the task needs no call to the vendor's API: a
// local dev server's test, an offline handler, a dry run. validate warns when such a task still
// has to call the API to pass (it isn't key_optional).
package nocall

import "regexp"

// phraseRE matches wording that says the task makes no call to the vendor's API. It is narrow on
// purpose: "locally" or "don't create a new project" also appear in tasks that call the API.
var phraseRE = regexp.MustCompile(`(?i)\b(no (api )?key is (needed|required)|no api key|` +
	`(you )?(don't|do not|won't|will not) need (an |a |the )?(api )?key|` +
	`without (touching|calling|hitting) (any |the )?(cloud|api|production|remote)\w*|without calling|` +
	`local (dev(elopment)? )?server|local emulator|offline|dry[- ]run|no cloud deploy)\b`)

// Phrase is the first phrase in text saying the task needs no call to the API, "" for none.
func Phrase(text string) string { return phraseRE.FindString(text) }
