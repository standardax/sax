package sax

import (
	"context"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxlock"
)

// SetGoldenStandIns installs TestCLIGolden's stand-ins in its child: the launcher in place of
// Docker, the pick classifier and memory baseline in place of the model APIs, and no Docker
// sweep, image check or image version.
func SetGoldenStandIns(l *runner.Launcher, classify measure.Classifier, memory measure.MemoryCaller) {
	cli.TestHooks.Launcher, cli.TestHooks.Classify, cli.TestHooks.Memory = l, classify, memory
	cli.SweepContainers = func(context.Context) ([]string, error) { return nil, nil }
	saxlock.ImagePresent = func(context.Context, string) (bool, error) { return true, nil }
	saxlock.ImageVersion = func(_ context.Context, image, cli string) (string, error) { return cli + " 1.0.0 (golden)", nil }
}
