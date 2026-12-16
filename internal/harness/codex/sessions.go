package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax/internal/sandbox"
)

// ModelFromSessions reads the model a Codex thread used from Codex's own session files under
// codexHome: sessions/**/rollout-<timestamp>-<thread id>[_<rollout id>].jsonl, a JSON line per
// item ({"timestamp", "type", "payload"}), where each turn writes a "turn_context" item whose
// payload has "model" (codex-rs/history/src/rollout_payload.rs, RolloutItem::TurnContext; the
// file name from codex-rs/rollout/src/rollout_file_name.rs). The last turn_context wins. Codex
// compresses rollouts older than a week to .jsonl.zst, which this doesn't read.
func ModelFromSessions(codexHome, threadID string) (string, error) {
	b, err := readRollouts(filepath.Join(codexHome, "sessions"), threadID)
	if err != nil {
		return "", err
	}
	if m := lastTurnModel(b); m != "" {
		return m, nil
	}
	return "", fmt.Errorf("Codex's session file for thread %s records no model", threadID)
}

// RolloutCap caps the rollout files sax reads for one thread, together, in bytes.
const RolloutCap = 64 << 20

// readRollouts reads a thread's rollout files under root (a sessions folder), each confined
// (sandbox.ReadInRoot: no link out of root, a regular file, at most RolloutCap bytes together), in name
// order (the name starts with its timestamp), joined.
func readRollouts(root, threadID string) ([]byte, error) {
	if threadID == "" {
		return nil, errors.New("no thread ID to find Codex's session file by")
	}
	var plain, compressed []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		id, zst, ok := rolloutThreadID(d.Name())
		if !ok || id != threadID {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if zst {
			compressed = append(compressed, rel)
		} else {
			plain = append(plain, rel)
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("reading Codex's session files: %w", err)
	}
	if len(plain) == 0 {
		if len(compressed) > 0 {
			return nil, fmt.Errorf("Codex's session file for thread %s is compressed (.zst), which sax can't read", threadID)
		}
		return nil, fmt.Errorf("no Codex session file for thread %s under %s", threadID, root)
	}
	sort.Slice(plain, func(i, j int) bool { return filepath.Base(plain[i]) < filepath.Base(plain[j]) })
	var out []byte
	for _, rel := range plain {
		left := RolloutCap - int64(len(out))
		if left <= 0 {
			return nil, fmt.Errorf("Codex's session files for thread %s pass %d MiB together", threadID, RolloutCap>>20)
		}
		b, err := sandbox.ReadInRoot(root, filepath.ToSlash(rel), left)
		if err != nil {
			return nil, fmt.Errorf("reading Codex's session file %s: %w", filepath.Base(rel), err)
		}
		out = append(out, b...)
		if len(b) > 0 && b[len(b)-1] != '\n' {
			out = append(out, '\n')
		}
	}
	return out, nil
}

// rolloutThreadID parses a rollout file's name, rollout-<timestamp>-<thread id>[_<rollout id>].jsonl
// (or .jsonl.zst), where the timestamp is YYYY-MM-DDTHH-MM-SS, as codex-rs
// rollout/src/rollout_file_name.rs (RolloutFileName::parse) does, and returns the thread ID, so a
// thread is matched by its whole ID, never as part of another's.
func rolloutThreadID(name string) (threadID string, compressed, ok bool) {
	core, found := strings.CutPrefix(name, "rollout-")
	if !found {
		return "", false, false
	}
	if c, found := strings.CutSuffix(core, ".jsonl.zst"); found {
		core, compressed = c, true
	} else if c, found := strings.CutSuffix(core, ".jsonl"); found {
		core = c
	} else {
		return "", false, false
	}
	const tsLen = len("2006-01-02T15-04-05")
	if len(core) <= tsLen+1 || core[tsLen] != '-' {
		return "", false, false
	}
	if _, err := time.Parse("2006-01-02T15-04-05", core[:tsLen]); err != nil {
		return "", false, false
	}
	ids := core[tsLen+1:]
	threadID, _, _ = strings.Cut(ids, "_")
	if threadID == "" {
		return "", false, false
	}
	return threadID, compressed, true
}

// lastTurnModel is the model of a rollout's last turn_context item.
func lastTurnModel(b []byte) string {
	model := ""
	for _, line := range bytes.Split(b, []byte("\n")) {
		if !bytes.Contains(line, []byte(`"turn_context"`)) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Model string `json:"model"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &l) == nil && l.Type == "turn_context" && l.Payload.Model != "" {
			model = l.Payload.Model
		}
	}
	return model
}

// lastTokenTotal is the thread's running token total as a rollout's last token_count event
// gives it (event_msg, payload.info.total_token_usage, written after each model response), and
// whether it gave one: the usage a turn cut before turn.completed streamed.
func lastTokenTotal(b []byte) (Usage, bool) {
	var total Usage
	found := false
	for _, line := range bytes.Split(b, []byte("\n")) {
		if !bytes.Contains(line, []byte(`"token_count"`)) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
				Info *struct {
					Total *Usage `json:"total_token_usage"`
				} `json:"info"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &l) == nil && l.Type == "event_msg" && l.Payload.Type == "token_count" &&
			l.Payload.Info != nil && l.Payload.Info.Total != nil {
			total, found = *l.Payload.Info.Total, true
		}
	}
	return total, found
}
