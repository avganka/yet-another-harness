package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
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
	t.Setenv("YAH_CODEX_MODEL", "")
	t.Setenv("YAH_CLAUDE_MODEL", "")
	for _, name := range []string{"claude", "codex", "opencode"} {
		t.Run(name, func(t *testing.T) {
			target := t.TempDir()
			t.Chdir(t.TempDir())
			source := "old harness's rules"
			if err := os.Mkdir(source, 0755); err != nil {
				t.Fatal(err)
			}
			fakeMigrationCLI(t, "YAH_"+strings.ToUpper(name)+"_BIN", `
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
	fakeMigrationCLI(t, "YAH_CODEX_BIN", "exit 42")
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
	t.Setenv("YAH_CODEX_MODEL", "")
	t.Setenv("YAH_CLAUDE_MODEL", "")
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
			if err := os.WriteFile(filepath.Join(target, ".yah.json"), []byte(`{"runtime_models":{"planner":"test-planner-model"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			fakeMigrationCLI(t, "YAH_"+strings.ToUpper(tc.name)+"_BIN", `printf '%s\n' "$@" > args`)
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
	t.Setenv("YAH_CODEX_MODEL", "")
	target := t.TempDir()
	fakeMigrationCLI(t, "YAH_CODEX_BIN", `printf '%s' "$1" > received`)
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

	ephemeral := filepath.Join(goBuildDir, "yah")
	if err := os.WriteFile(ephemeral, []byte("bin-data"), 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "bin", "yah")
	got := persistEphemeralBin(ephemeral, dst)
	if got != dst {
		t.Fatalf("expected persisted path %s, got %s", dst, got)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "bin-data" {
		t.Fatalf("persisted binary mismatch: %q %v", b, err)
	}

	// Non-ephemeral binaries and *.test binaries must not be copied.
	normal := filepath.Join(t.TempDir(), "yah")
	if err := os.WriteFile(normal, []byte("normal"), 0o755); err != nil {
		t.Fatal(err)
	}
	otherDst := filepath.Join(t.TempDir(), "unused", "yah")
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

func TestHelpFlagsHaveNoSideEffects(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	git := core.NewExecGitRunner()
	ctx := context.Background()
	_, _ = git.Run(ctx, dir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "workspace.json"), []byte(`{"repos_dir":"repos","repos":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// workspace sync --help must NOT create docs/workspace-services.md.
	if err := cmdWorkspace(ctx, []string{"sync", "--help"}); err != nil {
		t.Fatalf("workspace sync --help failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "docs", "workspace-services.md")); !os.IsNotExist(err) {
		t.Fatal("workspace sync --help produced side effects")
	}

	// gates install-hooks --help must NOT install hooks.
	if err := cmdGates(ctx, []string{"install-hooks", "--help"}); err != nil {
		t.Fatalf("gates install-hooks --help failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "hooks", "pre-commit")); !os.IsNotExist(err) {
		t.Fatal("gates install-hooks --help produced side effects")
	}

	// install --help must NOT create files.
	installDir := t.TempDir()
	if err := cmdInstall(ctx, []string{installDir, "--help"}); err != nil {
		t.Fatalf("install --help failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatal("install --help produced side effects")
	}

	// migrate / sync / update handle --help early even after unknown flags.
	if err := cmdMigrate(ctx, []string{"--unknown-flag", "--help"}); err != nil {
		t.Fatalf("migrate --help failed: %v", err)
	}
	if err := cmdSync(ctx, []string{"--unknown-flag", "--help"}); err != nil {
		t.Fatalf("sync --help failed: %v", err)
	}
	if err := cmdUpdate(ctx, []string{"--unknown-flag", "--help"}); err != nil {
		t.Fatalf("update --help failed: %v", err)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	_ = w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestSimplifiedCLISurfaceAndNonInteractiveInstall(t *testing.T) {
	ctx := context.Background()

	// yah info: config, --help, and subcommand --help dispatch.
	if err := cmdInfo(ctx, []string{"config"}); err != nil {
		t.Fatalf("info config failed: %v", err)
	}
	if err := cmdInfo(ctx, []string{"--help"}); err != nil {
		t.Fatalf("info --help failed: %v", err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"info", "runtime", "--help"}, "yah info runtime"},
		{[]string{"info", "models", "--help"}, "yah info models"},
		{[]string{"info", "config", "--help"}, "yah info config"},
		{[]string{"gates", "slop", "--help"}, "yah gates slop"},
		{[]string{"ext", "secrets", "--help"}, "yah ext secrets"},
	} {
		out := captureStdout(t, func() {
			if code := run(tc.args); code != 0 {
				t.Fatalf("run(%v) exited %d, want 0", tc.args, code)
			}
		})
		if !strings.Contains(out, tc.want) {
			t.Fatalf("run(%v) stdout = %q, want substring %q", tc.args, out, tc.want)
		}
	}

	// yah info runtime/models reject invalid flags and missing --runtime value.
	if err := cmdInfo(ctx, []string{"runtime", "--unknown"}); err == nil {
		t.Fatal("expected error for unknown flag in info runtime")
	}
	if err := cmdInfo(ctx, []string{"models", "--runtime"}); err == nil {
		t.Fatal("expected error for missing --runtime value in info models")
	}

	// yah gates slop exit codes: 0 (clean), 1 (findings & missing file), 2 (no args).
	slopDir := t.TempDir()
	cleanFile := filepath.Join(slopDir, "clean.md")
	if err := os.WriteFile(cleanFile, []byte("Simple factual note.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	slopFile := filepath.Join(slopDir, "slop.md")
	if err := os.WriteFile(slopFile, []byte("Let's delve into this tapestry of seamless synergy!\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"gates", "slop", cleanFile}); code != 0 {
		t.Fatalf("gates slop clean file exited %d, want 0", code)
	}
	if code := run([]string{"gates", "slop", slopFile}); code != 1 {
		t.Fatalf("gates slop dirty file exited %d, want 1", code)
	}
	if code := run([]string{"gates", "slop", filepath.Join(slopDir, "missing.md")}); code != 1 {
		t.Fatalf("gates slop missing file exited %d, want 1", code)
	}
	if code := run([]string{"gates", "slop"}); code != 2 {
		t.Fatalf("gates slop without args exited %d, want 2", code)
	}

	// Removed redundant flags must return unknown-flag errors.
	if err := cmdInstall(ctx, []string{"-i"}); err == nil {
		t.Fatal("expected error for removed -i flag in install")
	}
	if err := cmdInstall(ctx, []string{"--non-interactive"}); err == nil {
		t.Fatal("expected error for removed --non-interactive flag in install")
	}
	if err := cmdInstall(ctx, []string{"--profile", "minimal"}); err == nil {
		t.Fatal("expected error for removed --profile flag in install")
	}
	if err := cmdMigrate(ctx, []string{"--profile", "minimal"}); err == nil {
		t.Fatal("expected error for removed --profile flag in migrate")
	}
	if err := cmdSync(ctx, []string{"--with-hooks"}); err == nil {
		t.Fatal("expected error for removed --with-hooks flag in sync")
	}
	if err := cmdSync(ctx, []string{"--profile", "minimal"}); err == nil {
		t.Fatal("expected error for removed --profile flag in sync")
	}
	if err := cmdUpdate(ctx, []string{"--repo", "foo/bar"}); err == nil {
		t.Fatal("expected error for removed --repo flag in update")
	}
	if err := cmdUpdate(ctx, []string{"--version", "--force"}); err == nil {
		t.Fatal("expected error for --version followed by another flag")
	}

	// yah ext secrets list works outside any git repo.
	nonGitDir := t.TempDir()
	t.Setenv("HOME", nonGitDir)
	t.Chdir(nonGitDir)
	if err := cmdExt(ctx, []string{"secrets", "list"}); err != nil {
		t.Fatalf("ext secrets list outside git repo failed: %v", err)
	}

	// yah workspace migrate auto-initializes a non-workspace target directory.
	git := core.NewExecGitRunner()
	srcRepo := filepath.Join(t.TempDir(), "svc-api")
	if err := os.MkdirAll(srcRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, srcRepo, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(srcRepo, "README.md"), []byte("api\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, srcRepo, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, srcRepo, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	wsDir := t.TempDir()
	if err := cmdWorkspace(ctx, []string{"migrate", srcRepo, "--workspace-root", wsDir}); err != nil {
		t.Fatalf("workspace migrate auto-init failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "workspace.json")); err != nil {
		t.Fatalf("expected workspace.json auto-created: %v", err)
	}

	// Legacy workspace flags on yah install fail with a pointer to yah workspace.
	if err := cmdInstall(ctx, []string{"--register", "./svc"}); err == nil || !strings.Contains(err.Error(), "yah workspace register") {
		t.Fatalf("expected yah workspace hint for --register, got: %v", err)
	}

	// Removed duplicate top-level commands return exit code 2.
	for _, old := range []string{"setup", "slop-check", "secrets", "runtime", "models", "config"} {
		if code := run([]string{old}); code != 2 {
			t.Fatalf("expected exit code 2 for removed command %q, got %d", old, code)
		}
	}

	// yah install TMPDIR --no-commit --yes works cleanly without hanging.
	installDir := t.TempDir()
	if err := cmdInstall(ctx, []string{installDir, "--no-commit", "--yes"}); err != nil {
		t.Fatalf("install --yes failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "AGENTS.md")); err != nil {
		t.Fatalf("expected AGENTS.md installed: %v", err)
	}

	// yah gates check with 0 args defaults to HEAD and passes.
	repoDir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, repoDir, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, repoDir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, repoDir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repoDir)
	if err := cmdGates(ctx, []string{"check"}); err != nil {
		t.Fatalf("gates check with default HEAD failed: %v", err)
	}
	if err := cmdInfo(ctx, nil); err != nil {
		t.Fatalf("info summary failed: %v", err)
	}
}

func TestCmdSyncFlags(t *testing.T) {
	ctx := context.Background()
	if err := cmdSync(ctx, []string{"--help"}); err != nil {
		t.Fatalf("sync --help failed: %v", err)
	}
	dir := t.TempDir()
	if err := cmdInstall(ctx, []string{dir, "--no-commit", "--yes"}); err != nil {
		t.Fatalf("install failed: %v", err)
	}
	// Modify AGENTS.md managed block to verify --dry-run preserves it and -y updates it.
	agentsPath := filepath.Join(dir, "AGENTS.md")
	stale := "<!-- yah:start -->\nstale\n<!-- yah:end -->\n"
	if err := os.WriteFile(agentsPath, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cmdSync(ctx, []string{dir, "-y", "--dry-run"}); err != nil {
		t.Fatalf("cmdSync -y --dry-run failed: %v", err)
	}
	if got, _ := os.ReadFile(agentsPath); string(got) != stale {
		t.Fatalf("expected --dry-run to leave AGENTS.md unchanged")
	}
	if err := cmdSync(ctx, []string{dir, "--yes", "--no-commit"}); err != nil {
		t.Fatalf("cmdSync --yes --no-commit failed: %v", err)
	}
	if got, _ := os.ReadFile(agentsPath); strings.Contains(string(got), "stale") || !strings.Contains(string(got), "role-orchestrator.md") {
		t.Fatalf("expected cmdSync --yes to update AGENTS.md managed block, got:\n%s", string(got))
	}
}
