package saxcmd

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/checkconfig"
)

// A keyed wording asks for the result without "once" (an agent that reads it literally stops after
// an error it could fix); a task's closing replaces the sentence, empty drops it. Keyless keeps
// "once": there the key is expected to be turned down.
func TestKeyedWording(t *testing.T) {
	c := crawlkit(t)
	text := func(edit func(*Task), mode string) string {
		tk := c.Tasks[0]
		edit(&tk)
		return c.wording(tk, mode).Text
	}
	none := func(*Task) {}
	if got := text(none, modeKeyed); !strings.HasSuffix(got, `The API key is in {{env "crawlkit"}}. Run the code and tell me the result.`) || strings.Contains(got, "once") {
		t.Errorf("keyed: %q", got)
	}
	if got := text(func(tk *Task) { tk.KeyOptional = true }, modeKeyed); !strings.HasSuffix(got, `If you need an API key, it's in {{env "crawlkit"}}. Run the code and tell me the result.`) {
		t.Errorf("key-optional: %q", got)
	}
	closing := "Send me the page's title."
	if got := text(func(tk *Task) { tk.Closing = &closing }, modeKeyed); !strings.HasSuffix(got, `{{env "crawlkit"}}. Send me the page's title.`) {
		t.Errorf("closing: %q", got)
	}
	empty := ""
	if got := text(func(tk *Task) { tk.Closing = &empty }, modeKeyed); !strings.HasSuffix(got, `The API key is in {{env "crawlkit"}}.`) {
		t.Errorf("empty closing: %q", got)
	}
	if got := text(func(tk *Task) { tk.Closing = &closing }, modeKeyless); !strings.Contains(got, "Run the code once to check it.") || strings.Contains(got, closing) {
		t.Errorf("keyless: %q", got)
	}
	for _, bad := range []string{"Run it.\nThen stop.", `Use {{env "crawlkit"}}.`, "   ", "Run it.\u2028Then stop."} {
		cfg := crawlkit(t)
		cfg.Tasks[0].Closing = &bad
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "closing") {
			t.Errorf("closing %q: %v", bad, err)
		}
	}
}

// The defaults are byte for byte the wordings sax-check sent before they could be overridden: a
// config that overrides nothing keeps its case hashes.
func TestDefaultWordingsUnchanged(t *testing.T) {
	c := crawlkit(t)
	tk := Task{ID: "t", Prompt: "  Write a script that scrapes a page.\n"}
	opt := tk
	opt.KeyOptional = true
	acc := tk
	acc.Accountless = true
	for _, tc := range []struct {
		task Task
		mode string
		want string
	}{
		{tk, modeKeyed, `Write a script that scrapes a page. The API key is in {{env "crawlkit"}}. Run the code and tell me the result.`},
		{opt, modeKeyed, `Write a script that scrapes a page. If you need an API key, it's in {{env "crawlkit"}}. Run the code and tell me the result.`},
		{tk, modeKeyless, `Write a script that scrapes a page. The API key will be in {{env "crawlkit"}}; the one there now may not be active yet. Run the code once to check it. If Crawlkit turns the key down, that's expected: leave the code ready for when the key works and tell me how to run it.`},
		{acc, modeAccountless, `Write a script that scrapes a page.`},
	} {
		if w := c.wording(tc.task, tc.mode); w.Text != tc.want || w.ID != tc.mode {
			t.Errorf("%s: %+v\nwant %q", tc.mode, w, tc.want)
		}
	}
}

// Each sentence falls back from the task's field to wording's, then to sax-check's default; an
// empty one drops it; a key_optional task's key hint falls back to wording.key_optional_hint.
func TestWordingOverrides(t *testing.T) {
	s := func(v string) *string { return &v }
	c := crawlkit(t)
	c.Wording = &checkconfig.WordingConf{KeyHint: s("Your key: CRAWLKIT_API_KEY."), KeyOptionalHint: s(""),
		KeylessHint: s("The key in CRAWLKIT_API_KEY may be refused; leave the code ready."), Closing: s("Tell me what it printed.")}
	c.Tasks = []Task{
		{ID: "a", Prompt: "Do a."},
		{ID: "b", Prompt: "Do b.", KeyHint: s("Key: CRAWLKIT_API_KEY."), Closing: s(""), KeylessHint: s("")},
		{ID: "c", Prompt: "Do c.", KeyOptional: true, Outcome: []byte(`{"checks": [{"require": {"exists": {"from": "deliverable_last", "output": {"regex": "ok"}}}}]}`)},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		task int
		mode string
		want string
	}{
		{0, modeKeyed, "Do a. Your key: CRAWLKIT_API_KEY. Tell me what it printed."},
		{0, modeKeyless, "Do a. The key in CRAWLKIT_API_KEY may be refused; leave the code ready."},
		{1, modeKeyed, "Do b. Key: CRAWLKIT_API_KEY."},
		{1, modeKeyless, "Do b."},
		{2, modeKeyed, "Do c. Tell me what it printed."},
	} {
		if got := c.wording(c.Tasks[tc.task], tc.mode).Text; got != tc.want {
			t.Errorf("tasks[%d] %s: %q, want %q", tc.task, tc.mode, got, tc.want)
		}
	}
	p := c.Prompt(c.Tasks[1], modeKeyed)
	var froms []string
	for _, pt := range p.Parts {
		froms = append(froms, pt.Part+"="+pt.From+":"+pt.Text)
	}
	if got := strings.Join(froms, "|"); got != "prompt=tasks[1].prompt:Do b.|key_hint=tasks[1].key_hint:Key: CRAWLKIT_API_KEY.|closing=tasks[1].closing:" {
		t.Errorf("parts: %s", got)
	}
	// Every override is one line of plain text; a task's are refused on an accountless task, and
	// wording without a credential.
	for name, edit := range map[string]func(*Config){
		"wording.closing":       func(c *Config) { c.Wording = &checkconfig.WordingConf{Closing: s("a\nb")} },
		"wording.key_hint":      func(c *Config) { c.Wording = &checkconfig.WordingConf{KeyHint: s(`{{env "crawlkit"}}`)} },
		"wording.keyless_hint":  func(c *Config) { c.Wording = &checkconfig.WordingConf{KeylessHint: s("  ")} },
		"tasks[0].key_hint":     func(c *Config) { c.Tasks[0].KeyHint = s("a\tb") },
		"tasks[0].keyless_hint": func(c *Config) { c.Tasks[0].KeylessHint = s("{{runid}}") },
		"needs credential": func(c *Config) {
			c.Wording = &checkconfig.WordingConf{Closing: s("x")}
			c.Credential = nil
		},
	} {
		cfg := crawlkit(t)
		edit(cfg)
		var ps checkconfig.Problems
		if !errors.As(cfg.Validate(), &ps) || !slices.ContainsFunc(ps, func(p checkconfig.Problem) bool {
			return p.Field == name || name == "needs credential" && p.Field == "wording"
		}) {
			t.Errorf("%s: %v", name, ps)
		}
	}
}

// The notes: a wording that no longer names the key's variable, a keyless override that no longer
// says the key may be turned down, and keyed wording that limits reruns. Defaults raise none.
func TestPromptWarnings(t *testing.T) {
	s := func(v string) *string { return &v }
	c := crawlkit(t)
	if ws := c.PromptWarnings(); len(ws) != 0 {
		t.Fatalf("defaults: %v", ws)
	}
	c.Tasks = []Task{
		{ID: "a", Prompt: "Do a.", KeyHint: s("")},
		{ID: "b", Prompt: "Do b; the key is in OTHER_CRAWLKIT_API_KEY_2.", KeyHint: s(""), KeylessHint: s("Key: CRAWLKIT_API_KEY.")},
		{ID: "c", Prompt: "Write it. Run the script once.", KeylessHint: s("Key in CRAWLKIT_API_KEY; it may not work yet.")},
		{ID: "d", Prompt: "Once the job finishes, print its ID.", Closing: s("Make only one request.")},
		{ID: "e", Prompt: "Do e; the key is in CRAWLKIT_API_KEY.", KeyHint: s(""), KeylessHint: s("")},
	}
	var got []string
	for _, p := range c.PromptWarnings() {
		got = append(got, p.Field+" "+p.Message)
	}
	all := strings.Join(got, "\n")
	for _, want := range []string{
		"tasks[0].key_hint tasks[0] (a), keyed: the wording doesn't name CRAWLKIT_API_KEY",
		"tasks[1].key_hint tasks[1] (b), keyed: the wording doesn't name CRAWLKIT_API_KEY",
		"tasks[1].keyless_hint tasks[1] (b), keyless: the wording no longer says the key may be turned down",
		`tasks[2].prompt tasks[2] (c), keyed: tasks[2].prompt says "Run the script once"`,
		`tasks[3].closing tasks[3] (d), keyed: tasks[3].closing says "only one"`,
		"tasks[4].keyless_hint tasks[4] (e), keyless: the wording no longer says the key may be turned down",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
	for _, not := range []string{"(c), keyless", "(d), keyed: tasks[3].prompt", "(e), keyed", "(a), keyless", "(e), keyless: the wording doesn't name"} {
		if strings.Contains(all, not) {
			t.Errorf("unexpected %q in:\n%s", not, all)
		}
	}
	if len(got) != 6 {
		t.Errorf("%d warnings:\n%s", len(got), all)
	}
	if ws := c.PromptWarnings(modeKeyless); len(ws) != 2 {
		t.Errorf("keyless only: %v", ws)
	}
	var b bytes.Buffer
	printPrompts(&b, promptsIn(c, []string{modeKeyed}), c)
	for _, want := range []string{"  a, keyed:\n    Do a. Run the code and tell me the result.\n    key_hint: none (tasks[0].key_hint is empty)\n    closing (default): Run the code and tell me the result.\n",
		"    key_hint (default): The API key is in CRAWLKIT_API_KEY.\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("printPrompts lacks %q:\n%s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "keyless") {
		t.Errorf("printPrompts printed another mode:\n%s", b.String())
	}
}

func TestMachineManifest(t *testing.T) {
	for args, want := range map[string]bool{"-json": true, "--json=true": true, "-diff old.json": true, "-v": false, "": false, "-- -json": false} {
		if got := machineManifest(parseCommand("manifest", strings.Fields(args))); got != want {
			t.Errorf("%q: %v", args, got)
		}
	}
}
