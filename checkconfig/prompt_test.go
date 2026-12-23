package checkconfig

import (
	"strings"
	"testing"
	"time"
)

// Prompts covers every task in each mode it runs in; Precheck carries the wording notes as warnings;
// ForAgent fills the key's variable as sax does; NamesKey reads the variable as a whole name.
func TestPromptsAndPrecheck(t *testing.T) {
	empty := ""
	c := &Config{Product: "Acme", Credential: &Cred{Name: "acme", Env: "ACME_KEY"}, Accountless: &Accountless{},
		Tasks: []Task{{ID: "a", Prompt: "Do a.", KeyHint: &empty}, {ID: "b", Prompt: "Do b.", Accountless: true}}}
	var got []string
	for _, p := range c.Prompts() {
		got = append(got, p.Task+"/"+p.Mode+": "+p.Agent)
	}
	want := "a/keyless: Do a. The API key will be in ACME_KEY; the one there now may not be active yet. Run the code once to check it. If Acme turns the key down, that's expected: leave the code ready for when the key works and tell me how to run it.|" +
		"a/keyed: Do a. Run the code and tell me the result.|b/accountless: Do b."
	if s := strings.Join(got, "|"); s != want {
		t.Errorf("prompts:\n%s\nwant\n%s", s, want)
	}
	var notes []Problem
	for _, p := range c.Precheck(nil, time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)) {
		if p.Code == CodePrompt {
			notes = append(notes, p)
		}
	}
	if len(notes) != 1 || !notes[0].Warning || notes[0].Field != "tasks[0].key_hint" {
		t.Errorf("precheck notes: %+v", notes)
	}
	for text, want := range map[string]bool{"in ACME_KEY.": true, "ACME_KEY": true, "in $ACME_KEY,": true, "in MY_ACME_KEY.": false, "ACME_KEY_2": false, "ACME_KEYS": false, `{{env "acme"}}`: true} {
		if got := c.NamesKey(text); got != want {
			t.Errorf("NamesKey(%q) = %v", text, got)
		}
	}
	if (&Config{}).Prompt(Task{ID: "x", Prompt: "p"}, ModeKeyed).Agent != `p The API key is in {{env "key"}}. Run the code and tell me the result.` {
		t.Error("a config without a credential")
	}
}
