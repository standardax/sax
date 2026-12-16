package main

import (
	"strings"
	"testing"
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
