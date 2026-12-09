package sax

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

// InState reads what SetList recorded: one of the listed values, nothing when none was listed,
// and a value Set recorded as a list of one.
func TestInState(t *testing.T) {
	mk := func(state map[string]string) *Record {
		return newRecord(&rec.Record{State: state}, "", nil)
	}
	r := mk(map[string]string{"others": stateListMark + `["f1","42"]`, "one": "stg-9", "none": stateListMark + `[]`,
		"literal": `["f1"]`})
	for _, c := range []struct {
		m    Matcher
		v    any
		want bool
	}{
		{InState("others"), "f1", true},
		{InState("others"), "42", true},
		{InState("others"), 42, true}, // a path parameter's text compares as Eq does
		{InState("others"), "f2", false},
		{Not(InState("others")), "f2", true},
		{InState("one"), "stg-9", true},
		{InState("literal"), `["f1"]`, true}, // Set's value, which only looks like a list
		{InState("literal"), "f1", false},
		{InState("none"), "f1", false},
		{InState("unset"), "f1", false},
		{InState("unset"), "", false},
	} {
		if got := bindM(c.m, r).Match(c.v); got != c.want {
			t.Errorf("%s on %v = %v", describeM(c.m), c.v, got)
		}
	}
	if InState("others").Match("f1") {
		t.Error("an unbound InState matched")
	}
}

// The proxy gets InState as the listed values, resolved when the sandbox starts.
func TestInStateCompilesForTheProxy(t *testing.T) {
	g := Block("other runs' files", "GET", Host("api.files.example").Path("/files/{id}")).WhenParam("id", InState("others"))
	pgs, err := proxyGuards([]Guard{g}, runner.TemplateContext{State: map[string]string{"others": stateListMark + `["f1","f2"]`}})
	if err != nil {
		t.Fatal(err)
	}
	m := pgs[0].Params[0].Match
	if err := m.Compile(); err != nil {
		t.Fatal(err)
	}
	if m.Op != "one_of" || !m.Match("f2") || m.Match("f3") {
		t.Fatalf("compiled to %+v", m)
	}
	pgs, _ = proxyGuards([]Guard{g}, runner.TemplateContext{})
	m = pgs[0].Params[0].Match
	if err := m.Compile(); err != nil || m.Match("f1") || m.Match("") {
		t.Fatalf("with nothing listed it compiled to %+v (%v), which matches", m, err)
	}
}

// The per-run vendor state pattern (docs/author/vendor-state.md): Reset lists what a shared
// account already holds, and a guard hides those objects from the agent while its own stay
// reachable.
func TestGuardHidesOtherRunsObjects(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	files := Host("api.files.example")
	hide := Block("other runs' files", "*", files.Path("/files/{id}"), files.Path("/files/{id}/*")).
		WhenParam("id", InState("other_files"))
	var statuses []int
	var upstream []string
	play := func(turn string, cl *http.Client) string {
		for _, p := range []string{"/files/f-old", "/files/f-old/content", "/files/f-mine", "/files/f-grader"} {
			resp, err := cl.Get("https://api.files.example" + p)
			if err != nil {
				t.Errorf("request: %v", err)
				continue
			}
			resp.Body.Close()
			statuses = append(statuses, resp.StatusCode)
		}
		return "read"
	}
	var configs []proxy.Config
	l := proxyLauncher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream = append(upstream, r.URL.Path)
		w.Write([]byte(`{}`))
	}), play, &configs)
	var hidden int
	c := Case{ID: "state/hide", Wordings: []Wording{{ID: "w", Text: "read"}},
		World: World{Guards: []Guard{hide}, Reset: func(s *Setup) error {
			s.SetList("other_files", "f-old", "f-grader")
			return nil
		}},
		Drive: func(d *Driver) { d.Start() },
		Check: func(t *T, r *Record) {
			hidden = r.Requests().BlockedBy(hide).Len()
			t.Require(r.Requests().To(files.Path("/files/f-mine")).OK().Exists())
		},
	}
	v, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{403, 403, 200, 403}; len(statuses) != 4 || statuses[0] != want[0] || statuses[1] != want[1] || statuses[2] != want[2] || statuses[3] != want[3] {
		t.Fatalf("statuses %v, want %v", statuses, want)
	}
	if len(upstream) != 1 || upstream[0] != "/files/f-mine" || hidden != 3 || !v.Passed() {
		t.Fatalf("upstream saw %v, hidden %d, verdict %+v", upstream, hidden, v)
	}
}
