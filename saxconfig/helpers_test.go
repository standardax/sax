package saxconfig

import (
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

func (c *Config) stepsOf(t *testing.T, id string) []*step   { t.Helper(); return c.compiled[id][0] }
func (c *Config) cleanupOf(t *testing.T, id string) []*step { t.Helper(); return c.compiled[id][1] }

func saxtestJudge(t *testing.T, c *Config, cs sax.Case, p sax.Proof) saxtest.Result {
	t.Helper()
	return saxtest.Judge(t, c.Suite, cs, p)
}
