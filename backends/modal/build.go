package modal

import (
	"context"
	"debug/elf"
	"fmt"
	"os"
	"sync"

	"github.com/standardax/sax/internal/sandbox"
)

// builds holds the linux/amd64 binaries built in this process, by directory and command.
var builds struct {
	mu   sync.Mutex
	bins map[string]string
}

// buildAMD64 builds sax's cmd/<name> for linux/amd64 (Modal's platform, whatever the host's) in
// dir, where go build resolves sax's module, into sax's build cache (sandbox.BuildGo), never a
// run folder. Runs of one invocation share one build per directory.
func buildAMD64(ctx context.Context, dir, name string) (string, error) {
	key := dir + "|" + name
	builds.mu.Lock()
	defer builds.mu.Unlock()
	if bin, ok := builds.bins[key]; ok {
		if _, err := os.Stat(bin); err == nil {
			return bin, nil
		}
	}
	bin, err := sandbox.BuildGo(ctx, dir, "linux", "amd64", name, []string{"-trimpath"})
	if err != nil {
		return "", fmt.Errorf("modal: %w", err)
	}
	if builds.bins == nil {
		builds.bins = map[string]string{}
	}
	builds.bins[key] = bin
	return bin, nil
}

// checkAMD64 refuses a binary that isn't a linux/amd64 executable (a given Spec.ProxyBinary built
// for the host's Docker).
func checkAMD64(path string) error {
	f, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("modal: proxy binary %s: %w", path, err)
	}
	defer f.Close()
	if f.Machine != elf.EM_X86_64 || f.OSABI != elf.ELFOSABI_NONE && f.OSABI != elf.ELFOSABI_LINUX {
		return fmt.Errorf("modal: proxy binary %s is for %s, not linux/amd64", path, f.Machine)
	}
	return nil
}
