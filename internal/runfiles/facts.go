package runfiles

import (
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// Facts are what a record says of its capture, for verdict.Settle.
func Facts(r *rec.Record) verdict.RecordFacts {
	if r == nil {
		return verdict.RecordFacts{}
	}
	return verdict.RecordFacts{Stopped: r.Stopped, Incomplete: r.Incomplete, IncompleteKind: r.IncompleteKind,
		Unobserved: r.Unobserved, ConfigFault: rec.ConfigFault(r.Incomplete)}
}
