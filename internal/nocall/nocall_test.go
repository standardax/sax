package nocall

import "testing"

func TestPhrase(t *testing.T) {
	for text, want := range map[string]bool{
		"Test it end to end on my machine without touching any cloud environment. No key is needed for this.": true,
		"In a minimal local Node.js app (no cloud deploy needed), run it locally with the dev runner.":        true,
		"Write an offline webhook handler and test it with the sample payloads.":                              true,
		"Do a dry run first.":                            true,
		"Start the local dev server and send one event.": true,
		"Fetch the report from Acme, save it locally, and don't create a new project.": false,
		"Write the code that would set this up, but don't create the monitor.":         false,
		"Create a todo list and print its items. Use the API key in ACME_API_KEY.":     false,
	} {
		if got := Phrase(text) != ""; got != want {
			t.Errorf("Phrase(%q) = %q, want a phrase %v", text, Phrase(text), want)
		}
	}
}
