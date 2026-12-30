package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func chdirTemp(t *testing.T, dir string) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}

func TestInfoConfigCLI(t *testing.T) {
	// 1. Project with no config file: defaults apply.
	emptyDir := t.TempDir()
	chdirTemp(t, emptyDir)

	out := captureStdout(t, func() {
		if code := run([]string{"info", "config", "git.sync_strategy"}); code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	})
	if out != "merge\n" {
		t.Fatalf("got %q, want %q", out, "merge\n")
	}

	// Unset optional field -> empty stdout, exit 0.
	out = captureStdout(t, func() {
		if code := run([]string{"info", "config", "git.ticket_pattern"}); code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	})
	if out != "" {
		t.Fatalf("unset optional got %q, want empty", out)
	}

	// 2. Legacy docs/agent-workflow/config.json fallback + multiline string + array + unset.
	legacyDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(legacyDir, "docs", "agent-workflow"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyCfg := `{"packs":["backend"],"git":{"default_branch":"develop","rules_note":"line1\nline2"}}`
	if err := os.WriteFile(filepath.Join(legacyDir, "docs", "agent-workflow", "config.json"), []byte(legacyCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	chdirTemp(t, legacyDir)

	// Single array key -> 1-line JSON
	out = captureStdout(t, func() {
		if code := run([]string{"info", "config", "packs"}); code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	})
	if out != "[\"backend\"]\n" {
		t.Fatalf("packs got %q, want %q", out, "[\"backend\"]\n")
	}

	// Multi-key text mode
	out = captureStdout(t, func() {
		if code := run([]string{"info", "config", "packs", "git.default_branch", "git.ticket_pattern", "git.rules_note"}); code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	})
	wantMulti := "packs=[\"backend\"]\ngit.default_branch=develop\ngit.ticket_pattern=\ngit.rules_note=\"line1\\nline2\"\n"
	if out != wantMulti {
		t.Fatalf("multi got:\n%s\nwant:\n%s", out, wantMulti)
	}

	// Multi-key --json mode
	out = captureStdout(t, func() {
		if code := run([]string{"info", "config", "--json", "packs", "git.default_branch", "git.ticket_pattern"}); code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	})
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("--json output should be 1 line, got %q", out)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid json: %v (%q)", err, out)
	}
	if parsed["git.default_branch"] != "develop" || parsed["git.ticket_pattern"] != nil {
		t.Fatalf("unexpected --json map: %#v", parsed)
	}

	// 3. --schema mode
	out = captureStdout(t, func() {
		if code := run([]string{"info", "config", "--schema", "git.sync_strategy"}); code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	})
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, `"default":"merge"`) {
		t.Fatalf("--schema single got %q", out)
	}

	out = captureStdout(t, func() {
		if code := run([]string{"info", "config", "--schema", "git.sync_strategy", "git.finish_mode"}); code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	})
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, `"git.sync_strategy"`) || !strings.Contains(out, `"git.finish_mode"`) {
		t.Fatalf("--schema multi got %q", out)
	}

	out = captureStdout(t, func() {
		if code := run([]string{"info", "config", "--schema"}); code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	})
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, `"fields"`) {
		t.Fatalf("--schema full should be 1-line JSON, got len=%d", len(out))
	}

	// 4. Backward compatibility: bare `yah info config` is indented multi-line JSON.
	out = captureStdout(t, func() {
		if code := run([]string{"info", "config"}); code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
	})
	if strings.Count(out, "\n") <= 10 || !strings.Contains(out, "  \"fields\": {") {
		t.Fatalf("bare info config should remain indented, got %d lines", strings.Count(out, "\n"))
	}

	// 5. Error cases -> exit 1
	for _, args := range [][]string{
		{"info", "config", "foo.bar"},
		{"info", "config", "--unknown-flag"},
		{"info", "config", "--schema", "packs.foo"},
		{"info", "config", ""},
	} {
		if code := run(args); code != 1 {
			t.Errorf("run(%v) = %d, want 1", args, code)
		}
	}
}

func TestInfoConfigContextSavings(t *testing.T) {
	// Measure against the repository's real .yah.json and full ConfigSchema().
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	yahBytes, err := os.ReadFile(filepath.Join(repoRoot, ".yah.json"))
	if err != nil {
		t.Fatalf("read repo .yah.json: %v", err)
	}
	chdirTemp(t, repoRoot)

	fullSchemaOut := captureStdout(t, func() {
		if code := run([]string{"info", "config"}); code != 0 {
			t.Fatalf("bare info config failed: %d", code)
		}
	})
	syncOut := captureStdout(t, func() {
		if code := run([]string{"info", "config", "git.sync_strategy"}); code != 0 {
			t.Fatalf("git.sync_strategy failed: %d", code)
		}
	})
	multiOut := captureStdout(t, func() {
		if code := run([]string{"info", "config", "packs", "git.default_branch", "git.ticket_pattern"}); code != 0 {
			t.Fatalf("multi failed: %d", code)
		}
	})
	schemaSyncOut := captureStdout(t, func() {
		if code := run([]string{"info", "config", "--schema", "git.sync_strategy"}); code != 0 {
			t.Fatalf("--schema git.sync_strategy failed: %d", code)
		}
	})
	schemaAutoOut := captureStdout(t, func() {
		if code := run([]string{"info", "config", "--schema", "auto"}); code != 0 {
			t.Fatalf("--schema auto failed: %d", code)
		}
	})

	t.Logf("Context savings benchmark: .yah.json=%d B, full_schema=%d B | git.sync_strategy=%d B | multi(3)=%d B | --schema git.sync_strategy=%d B | --schema auto=%d B",
		len(yahBytes), len(fullSchemaOut), len(syncOut), len(multiOut), len(schemaSyncOut), len(schemaAutoOut))

	if len(syncOut) >= len(yahBytes)/10 {
		t.Fatalf("expected >90%% reduction for git.sync_strategy: %d vs %d", len(syncOut), len(yahBytes))
	}
	if len(multiOut) >= len(yahBytes)/5 {
		t.Fatalf("expected >80%% reduction for 3 keys: %d vs %d", len(multiOut), len(yahBytes))
	}
	if len(schemaSyncOut) >= len(fullSchemaOut)/20 {
		t.Fatalf("expected >95%% reduction for --schema git.sync_strategy: %d vs %d", len(schemaSyncOut), len(fullSchemaOut))
	}
	if len(schemaAutoOut) >= len(fullSchemaOut)/5 {
		t.Fatalf("expected >80%% reduction for --schema auto: %d vs %d", len(schemaAutoOut), len(fullSchemaOut))
	}
}
