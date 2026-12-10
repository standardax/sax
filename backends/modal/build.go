package modal

import (
	"context"
	"debug/elf"
	"fmt"

	"github.com/standardax/sax/internal/sandbox"
)

// buildAMD64 builds sax's cmd/<name> for linux/amd64 (Modal's platform, whatever the host's) in
// dir, where go build resolves sax's module, into sax's build cache, never a run folder. Runs of
// one invocation share one build per directory (sandbox.BuildLinuxFor).
func buildAMD64(ctx context.Context, dir, name string) (string, error) {
	bin, err := sandbox.BuildLinuxFor(ctx, dir, "amd64", name)
	if err != nil {
		return "", fmt.Errorf("modal: %w", err)
	}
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
