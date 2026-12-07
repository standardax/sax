// Package mailtrap links Mailtrap's Email Sandbox into a suite as an inbox provider for
// World.Inboxes: -inbox mailtrap, or InboxProvider("mailtrap?…") (the API token in
// MAILTRAP_API_TOKEN). Import it for its side effect, in the suite's main:
//
//	import _ "github.com/standardax/sax/integrations/mailtrap"
//
// Without it, mailtrap is refused with that import line. It adds no dependency.
package mailtrap

import "github.com/standardax/sax/internal/inbox/mailtrap"

func init() { mailtrap.Register() }
