package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func fakeMigrationCLI(t *testing.T, env, script string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-cli")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nset -eu\n"+script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(env, bin)
}

func TestMigrationConversation(t *testing.T) {
	t.Setenv("AGENT_FLOW_CODEX_MODEL", "")
	t.Setenv("AGENT_FLOW_CLAUDE_MODEL", "")
	for _, name := range []string{"claude", "codex", "opencode"} {
		t.Run(name, func(t *testing.T) {
			target := t.TempDir()
			t.Chdir(t.TempDir())
			source := "old harness's rules"
			if err := os.Mkdir(source, 0755); err != nil {
				t.Fatal(err)
			}
			fakeMigrationCLI(t, "AGENT_FLOW_"+strings.ToUpper(name)+"_BIN", `
if [ "$#" = 2 ]; then
  test "$1" = --prompt
  shift
fi
test "$#" = 1
printf '%s' "$1" > received
`)
			if err := cmdMigrate(context.Background(), []string{target, "--runtime", name, "--from", source, "--config-only"}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(target, "received"))
			if err != nil {
				t.Fatal(err)
			}
			prompt := string(data)
			if !strings.Contains(prompt, "migrate --prompt --from "+core.ShellQuote(core.ResolveClean(source))+" --config-only") || !strings.Contains(prompt, "До моего согласия") || strings.Contains(prompt, "--apply") {
				t.Fatal(prompt)
			}
		})
	}
}

func TestOrcaMigrationOpensFocusedChat(t *testing.T) {
	dir := t.TempDir()
	fakeMigrationCLI(t, "ORCA_CLI_COMMAND", `
case "$1 $2" in
 "agent list") result='{"agents":[]}' ;;
 "agent installed") result='{"agents":[{"id":"codex"}]}' ;;
 "account list") result='{}' ;;
 "agent launch")
   printf '%s\n' "$@" > launch
   result='{"outcome":{"kind":"structured","sessionId":"chat1"},"prompt":{"outcome":"submitted"}}' ;;
 "chat rename") printf '%s\n' "$@" > rename; result='{}' ;;
 *) exit 1 ;;
esac
printf '{"ok":true,"result":%s}' "$result"
`)
	if err := cmdMigrate(context.Background(), []string{dir, "--runtime", "orca"}); err != nil {
		t.Fatal(err)
	}
	for f, tokens := range map[string][]string{
		"launch": {"--worktree\npath:" + core.ResolveClean(dir), "--surface\nchat", "--focus", "migrate --prompt", "обсуди со мной план"},
		"rename": {"chat1", "Миграция · " + filepath.Base(dir)},
	} {
		data, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		for _, token := range tokens {
			if !strings.Contains(string(data), token) {
				t.Fatalf("missing %s: %s", token, data)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatal("applied without approval")
	}
}

func TestMigrationReportNeverLaunchesChat(t *testing.T) {
	dir := t.TempDir()
	fakeMigrationCLI(t, "AGENT_FLOW_CODEX_BIN", "exit 42")
	for _, flag := range []string{"--plan", "--prompt"} {
		if err := cmdMigrate(context.Background(), []string{dir, "--runtime", "codex", flag}); err != nil {
			t.Fatal(err)
		}
	}
	if err := cmdMigrate(context.Background(), []string{dir, "--plan", "--apply", "stale"}); err == nil {
		t.Fatal("accepted conflicting modes")
	}
}

func TestMigrationConversationPassesRuntimeModelForCodexAndClaude(t *testing.T) {
	t.Setenv("AGENT_FLOW_CODEX_MODEL", "")
	t.Setenv("AGENT_FLOW_CLAUDE_MODEL", "")
	for _, tc := range []struct {
		name      string
		wantModel bool
	}{
		{name: "codex", wantModel: true},
		{name: "claude", wantModel: true},
		{name: "opencode", wantModel: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := t.TempDir()
			if err := os.WriteFile(filepath.Join(target, ".agent-flow.json"), []byte(`{"runtime_models":{"planner":"test-planner-model"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			fakeMigrationCLI(t, "AGENT_FLOW_"+strings.ToUpper(tc.name)+"_BIN", `printf '%s\n' "$@" > args`)
			if err := cmdMigrate(context.Background(), []string{target, "--runtime", tc.name}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(target, "args"))
			if err != nil {
				t.Fatal(err)
			}
			args := string(data)
			hasModel := strings.Contains(args, "--model\ntest-planner-model\n")
			if hasModel != tc.wantModel {
				t.Fatalf("%s: wantModel=%v, args=%q", tc.name, tc.wantModel, args)
			}
		})
	}
}

func TestMigrationWorkspaceFlagForwardedToPrompt(t *testing.T) {
	t.Setenv("AGENT_FLOW_CODEX_MODEL", "")
	target := t.TempDir()
	fakeMigrationCLI(t, "AGENT_FLOW_CODEX_BIN", `printf '%s' "$1" > received`)
	if err := cmdMigrate(context.Background(), []string{target, "--runtime", "codex", "--workspace"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(target, "received"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "migrate --prompt --workspace") {
		t.Fatalf("expected --workspace forwarded in prompt, got: %s", data)
	}
}

func TestPersistEphemeralBin(t *testing.T) {
	goBuildDir, err := os.MkdirTemp(os.TempDir(), "go-build-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(goBuildDir) })

	ephemeral := filepath.Join(goBuildDir, "agent-flow")
	if err := os.WriteFile(ephemeral, []byte("bin-data"), 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "bin", "agent-flow")
	got := persistEphemeralBin(ephemeral, dst)
	if got != dst {
		t.Fatalf("expected persisted path %s, got %s", dst, got)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "bin-data" {
		t.Fatalf("persisted binary mismatch: %q %v", b, err)
	}

	// Non-ephemeral binaries and *.test binaries must not be copied.
	normal := filepath.Join(t.TempDir(), "agent-flow")
	if err := os.WriteFile(normal, []byte("normal"), 0o755); err != nil {
		t.Fatal(err)
	}
	otherDst := filepath.Join(t.TempDir(), "unused", "agent-flow")
	if got := persistEphemeralBin(normal, otherDst); got != normal {
		t.Fatalf("expected normal path unchanged, got %s", got)
	}
	if _, err := os.Stat(otherDst); !os.IsNotExist(err) {
		t.Fatal("non-ephemeral binary should not be copied")
	}

	testBin := filepath.Join(goBuildDir, "cmd.test")
	if err := os.WriteFile(testBin, []byte("test"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := persistEphemeralBin(testBin, otherDst); got != testBin {
		t.Fatalf("expected test binary unchanged, got %s", got)
	}
}

func TestMigrationManualRuntimeUsesConversationOpener(t *testing.T) {
	dir := t.TempDir()
	if err := cmdMigrate(context.Background(), []string{dir, "--runtime", "manual"}); err != nil {
		t.Fatal(err)
	}
}
