// Package clean is a fixture: Reset, Grade and Cleanup read the clock, the environment, files and
// the network, and Drive and Check don't. It is never compiled.
package clean

import (
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/standardax/sax"
)

func setup(s *sax.Setup) error {
	_ = os.Getenv("TOKEN")
	_, _ = http.Get("https://example.com")
	s.Set("at", time.Now().String())
	return nil
}

func grade(g *sax.Grader) {
	_, _ = os.ReadFile("/etc/hosts")
	g.Run("check", []string{"true"})
}

func norm(s string) string { return strings.TrimSpace(s) }

var Clean = sax.Case{
	ID:     "use/clean",
	Limits: sax.Limits{Timeout: 10 * time.Minute},
	World: sax.World{
		Reset:   setup,
		Cleanup: func(s *sax.Setup, r *sax.Record) error { _ = time.Now(); return nil },
	},
	Drive: func(d *sax.Driver) {
		s := d.Start()
		s.Wait(time.Second)
	},
	Grade: grade,
	Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Replies().Text(sax.Contains(norm(" ok "))).Exists())
		if n := r.Requests().Len(); n > 3 {
			t.Note("many requests: %d", n) // no assertion under the if
		}
	},
}
