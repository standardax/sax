// Package gcp links Google Cloud into a suite: Secret Manager references
// (gcpsm://project/name[/version]), run storage in a Cloud Storage bucket (-store
// gs://bucket/prefix) and Case.Exclusive's leases in one (-locks gs://bucket/prefix), all with
// Application Default Credentials through the standard library. Import it for its side effect,
// in the suite's main:
//
//	import _ "github.com/standardax/sax/integrations/gcp"
//
// Without it, gcpsm:// and gs:// are refused with that import line. It adds no dependency.
package gcp

import (
	"github.com/standardax/sax/internal/lock/gcslease"
	"github.com/standardax/sax/internal/secrets/gcpsm"
	"github.com/standardax/sax/internal/store/gcs"
)

func init() {
	gcpsm.Register()
	gcs.Register()
	gcslease.Register()
}
