package saxcmd

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/brief"
)

// The CLI's brief line says llms.txt as the brief found it (brief.Found.LLMS, which now agrees with probe.json: see
// internal/brief's TestBriefReadsTheLLMSTxtTheProbeFound).
func TestBriefPostLLMSTxt(t *testing.T) {
	for found, want := range map[bool]string{true: " · llms.txt", false: " · no llms.txt"} {
		b := &brief.Brief{Found: brief.Found{Pages: 4, LLMS: found}}
		lines := briefPost(b, "# Authoring brief: example.com\n", contractInput{}, false)
		if len(lines) < 2 || !strings.HasPrefix(lines[1], "  read: ") || !strings.Contains(lines[1], want) ||
			found && strings.Contains(lines[1], "no llms.txt") {
			t.Errorf("found %v: %q", found, lines)
		}
	}
}
