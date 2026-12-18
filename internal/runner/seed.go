package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/standardax/sax/internal/runfiles"
)

// seedWorkspace makes the agent's starting workspace and home in the run folder: the starting
// repo (copied or cloned), World.Skills and the candidate's, and the harness's own home. First it
// writes the run folder file (runfiles.RunFolderFile), so a run killed from here on, before its
// proxy's CA, is still a run's folder to discovery: the starting repo's own files (a record.json)
// are never read as a run.
func (r *run) seedWorkspace(ctx context.Context) error {
	spec, runDir, h := r.spec, r.runDir, r.h
	if err := markRunFolder(runDir); err != nil {
		return err
	}
	for _, d := range []string{"work", "home"} {
		if err := os.MkdirAll(filepath.Join(runDir, d), 0o700); err != nil {
			return err
		}
	}
	if spec.Repo != "" {
		n, err := copyRepo(spec.SuiteDir, spec.Repo, filepath.Join(runDir, "work"))
		if err != nil {
			return fmt.Errorf("copying the starting repo: %w", err)
		}
		if n > 0 {
			r.notes = append(r.notes, skippedNote(n, "the starting repo"))
		}
		if err := initRepo(ctx, filepath.Join(runDir, "work")); err != nil {
			return fmt.Errorf("making the starting repo a git repository: %w", err)
		}
	}
	if g := spec.RepoGit; g != nil {
		if err := cloneGitRepo(ctx, *g, filepath.Join(runDir, "work")); err != nil {
			return fmt.Errorf("cloning the starting repo: %w", err)
		}
	}
	home := filepath.Join(runDir, "home")
	if err := installSkills(spec.Skills, spec.SuiteDir, home); err != nil {
		return fmt.Errorf("installing skills: %w", err)
	}
	if spec.Replay != nil {
		// The candidate's skills: absolute folders, beside World.Skills.
		if err := installSkills(spec.Replay.Skills, "", home); err != nil {
			return fmt.Errorf("installing the candidate's skills: %w", err)
		}
	}
	if h.WriteHome != nil {
		if err := h.WriteHome(r.files()); err != nil {
			return fmt.Errorf("configuring %s in the agent's home: %w", h.Name, err)
		}
	}
	return nil
}

// copyRepo copies the starting repo (repo, relative to suiteDir) to dst, through an os.Root on
// the suite's folder (openInSuite).
func copyRepo(suiteDir, repo, dst string) (int, error) {
	root, err := openInSuite(suiteDir, repo)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	return copyRoot(root, dst)
}

// markRunFolder writes the empty run folder file in runDir, owner-only, through an os.Root on
// runDir (nothing outside it is written through a symlink).
func markRunFolder(runDir string) error {
	root, err := os.OpenRoot(runDir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(runfiles.RunFolderFile, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("marking the run folder: %w", err)
	}
	return f.Close()
}

// writeHarnessKey puts the harness's key (its placeholder, made by loadCredentials) into its own
// configuration in the agent's home, where it reads it, not the agent's environment (agentEnv):
// after seedWorkspace has written the rest of the home. A reference run has none.
func (r *run) writeHarnessKey() error {
	if key := r.harnessKey(); r.h.WriteKey != nil && key != "" {
		if err := r.h.WriteKey(r.files(), key); err != nil {
			return fmt.Errorf("giving %s its key in the agent's home: %w", r.h.Name, err)
		}
	}
	return nil
}

// harnessKey is the run's harness key as the agent holds it (its placeholder), "" in a run with
// none (a reference run).
func (r *run) harnessKey() string {
	if r.store.harness == nil {
		return ""
	}
	return r.store.harness.ph["api_key"]
}
