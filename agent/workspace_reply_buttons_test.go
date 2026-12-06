package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceReplyButtonsIsolationAndPersistence(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	cfg := Config{Cwd: first, DataDir: t.TempDir()}
	a := &Agent{cfg: cfg}
	base := []byte("# Rules\r\nDo not change these bytes.")
	name := filepath.Join(first, "AGENTS.md")
	if err := os.WriteFile(name, base, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.workspaceRPC("codexrm/workspace/add", map[string]any{"path": second}); err != nil {
		t.Fatal(err)
	}
	prepare := func(a *Agent, path string) {
		t.Helper()
		if err := a.prepareWorkspaceReplyButtons(context.Background(), nil, "thread/start", map[string]any{"cwd": path}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) []byte {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	prepare(a, first)
	prepare(a, first)
	if got := read(name); !bytes.HasPrefix(got, base) || bytes.Count(got, []byte(replyButtonsStart)) != 1 {
		t.Fatalf("unexpected managed instructions: %s", got)
	}
	if _, err := a.workspaceRPC("codexrm/workspace/replyButtons", map[string]any{"path": first, "enabled": false}); err != nil {
		t.Fatal(err)
	}
	a = &Agent{cfg: cfg} // a fresh process reads the persisted opt-out
	prepare(a, first)
	if got := read(name); !bytes.Equal(got, base) {
		t.Fatalf("did not restore the original instructions: %q", got)
	}
	prepare(a, second)
	if got := read(filepath.Join(second, "AGENTS.md")); !strings.Contains(string(got), replyButtonsStart) {
		t.Fatalf("separate workspace did not default to enabled: %s", got)
	}
	outside := t.TempDir()
	prepare(a, outside)
	if _, err := os.Stat(filepath.Join(outside, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("unexpected change outside registered workspaces: %v", err)
	}
	if _, err := a.workspaceRPC("codexrm/workspace/replyButtons", map[string]any{"path": outside, "enabled": true}); err == nil {
		t.Fatal("toggle accepted an unregistered directory")
	}
}

func TestWorkspaceReplyButtonsPreservesUserRules(t *testing.T) {
	for _, name := range []string{"AGENTS.md", "AGENTS.override.md"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			base := []byte("# User rules\nDo not touch.")
			if err := os.WriteFile(path, base, 0600); err != nil {
				t.Fatal(err)
			}
			if err := syncReplyButtonInstructions(dir, true); err != nil {
				t.Fatal(err)
			}
			withBlock, err := os.ReadFile(path)
			if err != nil || !bytes.Contains(withBlock, []byte(replyButtonsStart)) {
				t.Fatalf("managed block missing from %s: %v", path, err)
			}
			suffix := []byte("\n## Rules added later\n")
			if err := os.WriteFile(path, append(withBlock, suffix...), 0600); err != nil {
				t.Fatal(err)
			}
			if err := syncReplyButtonInstructions(dir, false); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, append(base, suffix...)) {
				t.Fatalf("user content changed: %q, %v", after, err)
			}
		})
	}
	raw := []byte("# My own codexrm-actions instructions\n")
	for _, enabled := range []bool{true, false} {
		if got, err := workspaceReplyInstructions(raw, enabled); err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("manual format rules were changed: %q, %v", got, err)
		}
	}
	raw = []byte(replyButtonsStart + "\nuser content")
	if _, err := workspaceReplyInstructions(raw, false); err == nil {
		t.Fatal("malformed managed block should not be removed")
	}
}

func TestWorkspaceReplyButtonsDoesNotFollowInstructionSymlink(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	outside := filepath.Join(second, "AGENTS.md")
	const original = "separate folder rules"
	if err := os.WriteFile(outside, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(first, "AGENTS.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := syncReplyButtonInstructions(first, true); err == nil {
		t.Fatal("modified a symlink")
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != original {
		t.Fatalf("outside file modified: %s, %v", got, err)
	}
}
