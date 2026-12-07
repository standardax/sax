// Package more is a fixture for the determinism analyzer's harder cases: dot imports, a package
// variable aliasing a forbidden function, goroutines started by a method, and uses beyond the
// clock and the filesystem. Each is marked with the word it should be reported for. It is never
// compiled.
package more

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"runtime"
	"sync"
	"time"
	. "time"

	"github.com/standardax/sax"
)

var clock = time.Now // ALIAS-AT

var later = clock

// steps is the suite's own type: its method named Go starts nothing.
type steps struct{}

func (steps) Go(name string) {}

var More = sax.Case{
	ID: "use/more",
	Check: func(t *sax.T, r *sax.Record) {
		_ = Now()   // DOT
		_ = later() // ALIAS
		var wg sync.WaitGroup
		wg.Go(func() {})                                                      // WG-GO
		ctx, cancel := context.WithTimeout(context.Background(), time.Second) // CTX
		defer cancel()
		_ = ctx
		_, _ = os.OpenRoot("/") // ROOT
		_ = time.Local          // LOCAL
		_ = runtime.NumCPU()    // RUNTIME
		var s string
		_, _ = fmt.Scanln(&s)       // SCAN
		_ = flag.Args()             // FLAG
		_ = httptest.NewServer(nil) // HTTPTEST
		_ = httptest.NewRecorder()
		_ = time.Duration(3) * Second
		steps{}.Go("check") // the suite's own Go: not a goroutine
		var opErr *net.OpError
		var dnsErr *net.DNSError
		err := fmt.Errorf("x")
		_ = errors.As(err, &opErr) || errors.As(err, &dnsErr) || errors.Is(err, net.ErrClosed) // net's error types: no network
		t.Require(r.Replies().Exists())
	},
}
