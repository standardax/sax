package repocheck

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The core links no integration: sax, results, checks, saxtest and the runner import nothing an
// integration package brings (internal/gcp, the integrations' internal packages, integrations/),
// so a suite without the blank import neither carries their code nor reaches their vendors.
func TestCoreLinksNoIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	chdirRoot(t)
	out, err := exec.Command("go", "list", "-deps", ".", "./results", "./checks", "./saxtest", "./internal/runner").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	integration := regexp.MustCompile(`^github\.com/standardax/sax/(integrations/.*|internal/gcp(/.*)?|internal/[a-z]+/(onepassword|gcpsm|gcs|gcslease|jev|mailtrap))$`)
	for _, p := range strings.Fields(string(out)) {
		if integration.MatchString(p) {
			t.Errorf("the core links %s", p)
		}
	}
	if !strings.Contains(string(out), "github.com/standardax/sax/internal/runner\n") {
		t.Fatalf("go list listed no runner:\n%s", out)
	}
}
