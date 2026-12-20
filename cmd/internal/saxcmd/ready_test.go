package saxcmd

import (
	"testing"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/ready"
)

// vendor.json's credential.refusals and tasks[].ready reach the lowered credential and case, in
// keyed and keyless runs alike; ready false opts the case out; neither set leaves both empty.
func TestReadyLowered(t *testing.T) {
	c := crawlkit(t)
	c.Credential.Refusals = []ready.Refusal{{Methods: []string{"GET"}, Host: "api.crawlkit.example", Paths: []string{"/v2/flags"}, Status: 404,
		BodyEmpty: true, Placement: "header:Authorization", Why: "the docs"}}
	c.Tasks[0].Ready = &checkconfig.TaskReady{Expect: ready.Expect{Docs: []string{"https://docs.crawlkit.example/scrape"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{modeKeyed, modeKeyless} {
		tc := c.taskCase(c.Tasks[0], ".", ".", mode)
		if tc.Ready == nil || tc.Ready.Docs[0] != "https://docs.crawlkit.example/scrape" || tc.ReadyOff {
			t.Errorf("%s: ready %+v", mode, tc.Ready)
		}
		if cr := tc.World.Credentials; len(cr) != 1 || len(cr[0].Refusals) != 1 || cr[0].Refusals[0].Paths[0] != "/v2/flags" {
			t.Errorf("%s: credentials %+v", mode, cr)
		}
	}
	c.Tasks[0].Ready = &checkconfig.TaskReady{Off: true}
	if tc := c.taskCase(c.Tasks[0], ".", ".", modeKeyless); tc.Ready != nil || !tc.ReadyOff {
		t.Errorf("ready false: %+v %v", tc.Ready, tc.ReadyOff)
	}
	plain := crawlkit(t)
	if tc := plain.taskCase(plain.Tasks[0], ".", ".", modeKeyless); tc.Ready != nil || tc.ReadyOff || tc.World.Credentials[0].Refusals != nil {
		t.Errorf("neither declared: %+v", tc)
	}
}
