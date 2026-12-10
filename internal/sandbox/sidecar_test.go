package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCheckSidecars(t *testing.T) {
	for _, cs := range [][]Sidecar{
		{{Name: "Mail", Image: "x"}}, {{Name: "proxy", Image: "x"}}, {{Name: "1mail", Image: "x"}},
		{{Name: "mail", Image: ""}}, {{Name: "mail", Image: "-v"}}, {{Name: "mail", Image: "x"}, {Name: "mail", Image: "y"}},
	} {
		if CheckSidecars(cs) == nil {
			t.Errorf("accepted %+v", cs)
		}
	}
	if err := CheckSidecars([]Sidecar{{Name: "mailpit", Image: "axllent/mailpit:v1"}, {Name: "db-2", Image: "postgres:17"}}); err != nil {
		t.Fatal(err)
	}
}

func TestWaitHealthy(t *testing.T) {
	old := healthInterval
	healthInterval = time.Millisecond
	t.Cleanup(func() { healthInterval = old })
	n := 0
	ok := func(ctx context.Context, argv []string) (ExecResult, error) {
		n++
		if n < 3 {
			return ExecResult{ExitCode: 1}, nil
		}
		return ExecResult{}, nil
	}
	c := Sidecar{Name: "mail", Health: []string{"ready"}, HealthTimeout: time.Second}
	if err := WaitHealthy(context.Background(), c, ok, nil); err != nil || n != 3 {
		t.Fatalf("%v after %d checks", err, n)
	}
	never := func(ctx context.Context, argv []string) (ExecResult, error) {
		return ExecResult{ExitCode: 2, Stderr: []byte("connection refused")}, nil
	}
	c.HealthTimeout = 50 * time.Millisecond
	err := WaitHealthy(context.Background(), c, never, nil)
	if err == nil || !strings.Contains(err.Error(), "wasn't healthy within 50ms") || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("timeout: %v", err)
	}
	c.HealthTimeout = time.Hour
	dead := func(ctx context.Context) error { return errors.New("exited (code 1)") }
	if err := WaitHealthy(context.Background(), c, never, dead); err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatalf("dead: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WaitHealthy(ctx, c, never, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	if err := WaitHealthy(context.Background(), Sidecar{Name: "x"}, never, nil); err != nil {
		t.Fatalf("no health check: %v", err)
	}
}

type noSidecars struct{ Docker }

func (noSidecars) Name() string               { return "plain" }
func (noSidecars) Capabilities() Capabilities { return Capabilities{StrictEgress: true} }

func TestStartSidecarsNeedsTheCapability(t *testing.T) {
	_, err := StartSidecars(context.Background(), noSidecars{}, SidecarSpec{Sidecars: []Sidecar{{Name: "m", Image: "x"}}})
	if err == nil || !strings.Contains(err.Error(), "the plain sandbox backend has no sidecars") {
		t.Fatal(err)
	}
}
