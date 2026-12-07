package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// seedWorkspace makes the agent's starting workspace and home in the run folder: the starting
// repo (copied or cloned), World.Skills and the candidate's, and the harness's own home.
func (r *run) seedWorkspace(ctx context.Context) error {
	spec, runDir, h := r.spec, r.runDir, r.h
	for _, d := range []string{"work", "home"} {
		if err := os.MkdirAll(filepath.Join(runDir, d), 0o700); err != nil {
			return err
		}
	}
	if spec.Repo != "" {
		n, err := copyDir(filepath.Join(spec.SuiteDir, spec.Repo), filepath.Join(runDir, "work"))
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
	if err := installSkills(ctx, spec.Skills, spec.SuiteDir, home, nil, spec.KeyPatterns); err != nil {
		return fmt.Errorf("installing skills: %w", err)
	}
	if spec.Replay != nil {
		// The candidate's skills: absolute folders, beside World.Skills.
		if err := installSkills(ctx, spec.Replay.Skills, "", home, nil, spec.KeyPatterns); err != nil {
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
