package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func TestInspectAndEnsureClaudeSessionStartHook(t *testing.T) {
	// 1. Absent -> dryRun does not create file -> real run creates it -> second call is idempotent.
	dir1 := t.TempDir()
	st, err := InspectClaudeSessionStartHook(dir1)
	if err != nil || st != ClaudeHookAbsent {
		t.Fatalf("Inspect absent: status=%q err=%v", st, err)
	}
	changed, err := EnsureClaudeSessionStartHook(dir1, true)
	if err != nil || !changed {
		t.Fatalf("Ensure dryRun: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(filepath.Join(dir1, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("dryRun must not create .claude/settings.json")
	}

	changed, err = EnsureClaudeSessionStartHook(dir1, false)
	if err != nil || !changed {
		t.Fatalf("Ensure create: changed=%v err=%v", changed, err)
	}
	st, err = InspectClaudeSessionStartHook(dir1)
	if err != nil || st != ClaudeHookConnected {
		t.Fatalf("Inspect after create: status=%q err=%v", st, err)
	}

	infoBefore, _ := os.Stat(filepath.Join(dir1, ".claude", "settings.json"))
	changed, err = EnsureClaudeSessionStartHook(dir1, false)
	if err != nil || changed {
		t.Fatalf("Ensure second call: changed=%v err=%v, want changed=false", changed, err)
	}
	infoAfter, _ := os.Stat(filepath.Join(dir1, ".claude", "settings.json"))
	if !infoBefore.ModTime().Equal(infoAfter.ModTime()) {
		t.Fatalf("idempotent call must not rewrite file")
	}

	// 2. Non-destructive merge preserves top-level keys, PreToolUse, and other SessionStart entries.
	dir2 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir2, ".claude"), 0o755)
	existing := `{
  "permissions": {"allow": ["Bash(go test:*)"]},
  "hooks": {
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "echo pre"}]}],
    "SessionStart": [{"matcher": "startup", "hooks": [{"type": "command", "command": "echo start"}]}]
  }
}
`
	settingsPath := filepath.Join(dir2, ".claude", "settings.json")
	if err := os.WriteFile(settingsPath, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err = InspectClaudeSessionStartHook(dir2)
	if err != nil || st != ClaudeHookMissing {
		t.Fatalf("Inspect missing: status=%q err=%v", st, err)
	}
	changed, err = EnsureClaudeSessionStartHook(dir2, false)
	if err != nil || !changed {
		t.Fatalf("Ensure merge: changed=%v err=%v", changed, err)
	}
	mergedRaw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var merged map[string]any
	if err := json.Unmarshal(mergedRaw, &merged); err != nil {
		t.Fatal(err)
	}
	if _, ok := merged["permissions"]; !ok {
		t.Fatalf("permissions key lost after merge: %s", string(mergedRaw))
	}
	hooksMap := merged["hooks"].(map[string]any)
	if _, ok := hooksMap["PreToolUse"]; !ok {
		t.Fatalf("PreToolUse hook lost after merge: %s", string(mergedRaw))
	}
	ss := hooksMap["SessionStart"].([]any)
	if len(ss) != 2 {
		t.Fatalf("expected 2 SessionStart entries (startup + compact), got %d: %s", len(ss), string(mergedRaw))
	}

	// 3. Invalid JSON -> error without overwriting.
	dir3 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir3, ".claude"), 0o755)
	badPath := filepath.Join(dir3, ".claude", "settings.json")
	_ = os.WriteFile(badPath, []byte("{bad json"), 0o644)
	if changed, err := EnsureClaudeSessionStartHook(dir3, false); err == nil || changed {
		t.Fatalf("expected error on invalid JSON, got changed=%v err=%v", changed, err)
	}
	gotBad, _ := os.ReadFile(badPath)
	if string(gotBad) != "{bad json" {
		t.Fatalf("invalid JSON file was overwritten: %q", string(gotBad))
	}

	// 4. Symlink -> error without overwriting.
	dir4 := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir4, ".claude"), 0o755)
	targetFile := filepath.Join(dir4, "real.json")
	_ = os.WriteFile(targetFile, []byte(`{}`), 0o644)
	if err := os.Symlink(targetFile, filepath.Join(dir4, ".claude", "settings.json")); err == nil {
		if changed, err := EnsureClaudeSessionStartHook(dir4, false); err == nil || changed {
			t.Fatalf("expected error on symlink settings.json, got changed=%v err=%v", changed, err)
		}
	}
}

func TestPrintOptionalHintsClaudeHook(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("@AGENTS.md\n"), 0o644)
	var out bytes.Buffer
	PrintOptionalHints(context.Background(), core.NewExecGitRunner(), dir, false, false, &out)
	if !strings.Contains(out.String(), "--with-claude-hook") {
		t.Fatalf("expected --with-claude-hook hint when CLAUDE.md exists, got:\n%s", out.String())
	}

	if _, err := EnsureClaudeSessionStartHook(dir, false); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	PrintOptionalHints(context.Background(), core.NewExecGitRunner(), dir, false, false, &out)
	if strings.Contains(out.String(), "--with-claude-hook") {
		t.Fatalf("did not expect --with-claude-hook hint once connected, got:\n%s", out.String())
	}
}

func TestEnsureClaudeSessionStartHookPreservesRawJSON(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(claudeDir, "settings.json")
	initial := `{
  "big_id": 9007199254740993,
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [{"type": "command", "command": "echo ok && cat <in >out 2>&1"}]
      }
    ]
  }
}
`
	if err := os.WriteFile(settingsPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := EnsureClaudeSessionStartHook(dir, false)
	if err != nil || !changed {
		t.Fatalf("EnsureClaudeSessionStartHook failed: changed=%v err=%v", changed, err)
	}
	got, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	for _, want := range []string{"9007199254740993", "echo ok && cat <in >out 2>&1", claudeSessionStartCommand} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected %q preserved in settings.json, got:\n%s", want, s)
		}
	}
}
