// Package bad is a fixture for the determinism analyzer: every forbidden use is marked with the
// word it should be reported for. It is never compiled.
package bad

import (
	crand "crypto/rand"
	"log"
	"math/rand"
	"net"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/standardax/sax"
)

type helper struct{}

func (helper) elapsed(start time.Time) float64 { return time.Since(start).Seconds() } // CLOCK-METHOD

func pick() int { return rand.Intn(3) } // RAND-HELPER

func deeper() int { return pick() }

func readConfig() string {
	b, _ := os.ReadFile("config.json") // FS
	return string(b)
}

var tick = func() time.Time { return time.Now() } // CLOCK-VAR

var started = time.Now() // CLOCK-INIT

var stamps = []func() time.Time{time.Now} // CLOCK-COMPOSITE

func checkWith(extra string) func(t *sax.T, r *sax.Record) {
	return func(t *sax.T, r *sax.Record) {
		resp, _ := http.Get("https://example.com/" + extra) // HTTP-FACTORY
		_ = resp
	}
}

func asserts(t *sax.T, r *sax.Record) {
	t.Require(r.Requests().Exists())
}

var guards = []sax.Guard{sax.Block("prod", "*", sax.Host("api.example.com").Any())}

var Bad = sax.Case{
	ID: "use/bad",
	Drive: func(d *sax.Driver) {
		key := os.Getenv("KEY") // ENV-DRIVE
		_ = tick()
		d.Start()
		_ = key
	},
	Check: func(t *sax.T, r *sax.Record) {
		start := time.Now() // CLOCK
		_ = started
		_ = stamps
		_ = deeper()
		_ = readConfig()
		var h helper
		_ = h.elapsed(start)
		buf := make([]byte, 4)
		_, _ = crand.Read(buf)                       // CRYPTO
		go func() {}()                               // GOROUTINE
		conn, _ := net.Dial("tcp", "example.com:80") // NET
		_ = conn
		_ = http.StatusOK                          // allowed: a constant
		_, _ = net.SplitHostPort("example.com:80") // allowed: parsing
		if r.Commands().Len() > 99 {
			os.Exit(3)       // EXIT
			log.Fatalf("x")  // LOG-FATAL
			runtime.Goexit() // GOEXIT
		}

		if r.Requests().Len() > 0 {
			t.Require(r.Replies().Exists()) // WARN-IF
		}
		req, u := t.Require, t
		if r.Commands().Len() > 1 {
			req(r.Replies().Exists())      // WARN-METHOD-VALUE
			u.Never(r.Commands().Exists()) // WARN-COPY
		}
		for _, g := range guards {
			t.Never(r.Requests().BlockedBy(g).Exists()) // fine: a package-level list
		}
		switch r.Harness().Name {
		case "codex":
			asserts(t, r) // WARN-HELPER
		}
		t.Branch(r.HarnessIs("codex"), func(t *sax.T) {
			t.Require(r.Commands().Exists()) // fine: Branch
		})
	},
	Grade: func(g *sax.Grader) {
		_ = os.Getenv("GRADE_ONLY")
		_, _ = http.Get("https://example.com/grade")
		_ = time.Now()
	},
	World: sax.World{
		Reset: func(s *sax.Setup) error {
			_ = os.Getenv("RESET_ONLY")
			_, _ = http.Get("https://example.com/reset")
			return nil
		},
		Cleanup: func(s *sax.Setup, r *sax.Record) error {
			_ = time.Now()
			_, _ = os.ReadFile("cleanup.json")
			return nil
		},
	},
}

var Factory = sax.Case{
	ID:    "use/factory",
	Drive: drive,
	Check: checkWith("x"),
}

func drive(d *sax.Driver) {
	d.Start()
	for i := 0; i < pick(); i++ { // a branch in Drive (and RAND through pick)
		d.Note("again")
	}
}

func Suite() *sax.Suite {
	return sax.NewSuite(sax.Product{Name: "Bad"}, sax.Cases(Bad, Factory),
		sax.Baseline("clock", func(t *sax.T, r *sax.Record) {
			_ = time.Now().Unix() // CLOCK-BASELINE
		}))
}
