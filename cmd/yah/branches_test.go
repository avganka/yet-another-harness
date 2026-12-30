package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/installer"
	"yah/internal/role"
)

func TestReleaseWorktreeCLI(t *testing.T) {
	ctx := t.Context()
	git := core.NewExecGitRunner()
	root := t.TempDir()
	run := func(args ...string) string {
		out, err := git.Run(ctx, root, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("init", "-b", "master")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("commit", "--allow-empty", "-m", "init")
	preset, err := installer.GitFlowPreset("release", "master", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := installer.ApplySyncUpgrade(root, installer.SyncUpgradeInput{RootGitPreset: preset}); err != nil {
		t.Fatal(err)
	}
	if err := cmdInstall(ctx, []string{root, "--yes", "--no-commit"}); err != nil {
		t.Fatal(err)
	}
	run("add", ".yah.json")
	run("commit", "-m", "policy")
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.EffectiveGit()
	if g.DefaultBranch != "master" || g.Branches["release"].From != "master" {
		t.Fatal(g)
	}
	if _, _, err := g.ResolveTask(ctx, git, root, "", ""); err == nil || !strings.Contains(err.Error(), "от master") {
		t.Fatal(err)
	}
	remote := t.TempDir()
	run("init", "--bare", remote)
	run("remote", "add", "origin", remote)
	run("branch", "release/v1")
	run("update-ref", "refs/remotes/origin/release/v1", "HEAD")
	if _, target, err := g.ResolveTask(ctx, git, root, "", ""); err != nil || target != "release/v1" {
		t.Fatal(target, err)
	}
	run("update-ref", "refs/remotes/origin/release/v2", "HEAD")
	if _, _, err := g.ResolveTask(ctx, git, root, "", ""); err == nil || !strings.Contains(err.Error(), "release/v1, release/v2") {
		t.Fatal(err)
	}
	run("branch", "release/v3")
	run("commit", "--allow-empty", "-m", "advance master")
	base := t.TempDir()
	t.Setenv("YAH_WORKTREE_DIR", base)
	if err := cmdWorktree(ctx, []string{root, "demo", "--runtime", "manual", "--type", "feature", "--target", "release/v3"}); err != nil {
		t.Fatal(err)
	}
	if run("rev-parse", "feature/demo") != run("rev-parse", "release/v3") {
		t.Fatal("wrong base")
	}
	store := core.NewFileStateStore(git)
	file, err := store.StatePath(ctx, filepath.Join(base, "demo"), "demo")
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Load(file)
	if err != nil || s.TargetBranch != "release/v3" || s.WorkType != "feature" {
		t.Fatal(s, err)
	}
	if err := cmdWorktree(ctx, []string{root, "urgent", "--runtime", "manual", "--type", "hotfix"}); err != nil {
		t.Fatal(err)
	}
	if run("rev-parse", "hotfix/urgent") != run("rev-parse", "master") {
		t.Fatal("wrong hotfix base")
	}

	// Explicit --target must match the task's `into` role pattern and exist in Git.
	if err := cmdWorktree(ctx, []string{root, "bad-role", "--runtime", "manual", "--type", "feature", "--target", "master"}); err == nil || !strings.Contains(err.Error(), "не подходит") {
		t.Fatalf("expected role mismatch error for --type feature --target master, got %v", err)
	}
	if err := cmdWorktree(ctx, []string{root, "bad-ref", "--runtime", "manual", "--type", "feature", "--target", "release/v999", "--base", "HEAD"}); err == nil || !strings.Contains(err.Error(), "не найдена") {
		t.Fatalf("expected missing branch error for nonexistent --target, got %v", err)
	}

	// Re-running planner / --existing worktree without repeating --type / --target hydrates persisted selection,
	// even when multiple release/v* branches exist or when feature was created as hotfix.
	if err := cmdWorktree(ctx, []string{root, "demo", "--runtime", "manual", "--existing"}); err != nil {
		t.Fatalf("worktree --existing without --target failed: %v", err)
	}
	hctx, err := buildHarnessContext(ctx, root, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := role.Launch(ctx, hctx, role.LaunchOptions{Role: "planner", Slug: "demo", Task: "resume brief"}); err != nil {
		t.Fatalf("planner resume on multi-release feature without --target failed: %v", err)
	}
	if _, err := role.Launch(ctx, hctx, role.LaunchOptions{Role: "planner", Slug: "urgent", Fallback: true, Task: "fallback brief"}); err != nil {
		t.Fatalf("planner fallback on hotfix without --type failed: %v", err)
	}
	urgentWT := filepath.Join(base, "urgent")
	urgentFeatDir := filepath.Join(urgentWT, "docs", "features", "urgent")
	if err := os.MkdirAll(urgentFeatDir, 0o755); err != nil {
		t.Fatal(err)
	}
	specContent := []byte("# Spec\n- Ревизия — 1\n- Состояние — согласована\n\n## Критерии приёмки\n- ok\n")
	if err := os.WriteFile(filepath.Join(urgentFeatDir, "spec.md"), specContent, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.WithLock(ctx, urgentWT, "urgent", func(st *core.FlowState, save func(string) error) error {
		st.Token = "tok123"
		st.Rev = "1"
		st.Spec = core.BytesDigest(specContent)
		return save("building")
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := role.Launch(ctx, hctx, role.LaunchOptions{Role: "builder", Slug: "urgent", DispatchToken: "tok123"}); err != nil {
		t.Fatalf("builder launch on hotfix branch without --branch failed: %v", err)
	}
	if _, err := role.Launch(ctx, hctx, role.LaunchOptions{Role: "planner", Slug: "demo", Task: "conflict", Selection: core.TaskSelection{WorkType: "hotfix"}}); err == nil || !strings.Contains(err.Error(), "уже выбраны") {
		t.Fatalf("expected conflicting --type on existing feature to fail, got %v", err)
	}

	// Unknown --type in cmdRole must fail in ResolveSelection before branch validation.
	t.Chdir(root)
	if err := cmdRole(ctx, []string{"planner", "demo", "--type", "nonexistent", "--no-worktree"}); err == nil || !strings.Contains(err.Error(), "nonexistent") {
		t.Fatalf("expected ResolveSelection error for unknown --type, got %v", err)
	}
	for _, helpFlag := range []string{"-h", "--help"} {
		if err := infoGit(ctx, []string{helpFlag}); err != nil {
			t.Fatalf("infoGit %s failed: %v", helpFlag, err)
		}
	}

	// Verify infoGit text and --json output for merged vs fresh release branches.
	run("checkout", "master")
	run("checkout", "-b", "release/v0.9.0")
	run("commit", "--allow-empty", "-m", "v0.9.0 prep")
	run("checkout", "master")
	run("merge", "--no-ff", "release/v0.9.0", "-m", "merge v0.9.0")
	run("branch", "release/v1.0.0", "master")

	captureInfoGit := func(args ...string) string {
		old := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		callErr := infoGit(ctx, args)
		_ = w.Close()
		os.Stdout = old
		out, _ := io.ReadAll(r)
		_ = r.Close()
		if callErr != nil {
			t.Fatal(callErr)
		}
		return string(out)
	}
	textOut := captureInfoGit()
	if !strings.Contains(textOut, "release/v0.9.0 (уже в master)") || strings.Contains(textOut, "release/v1.0.0 (уже в") {
		t.Fatalf("unexpected infoGit text output:\n%s", textOut)
	}
	jsonOut := captureInfoGit("--json")
	var parsed struct {
		Active map[string][]string            `json:"active"`
		Merged map[string]map[string][]string `json:"merged"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &parsed); err != nil {
		t.Fatalf("invalid infoGit json: %v\n%s", err, jsonOut)
	}
	if len(parsed.Merged["release"]["release/v0.9.0"]) != 1 || parsed.Merged["release"]["release/v0.9.0"][0] != "master" {
		t.Fatalf("expected release/v0.9.0 in merged json, got %+v", parsed.Merged)
	}
	if len(parsed.Merged["release"]["release/v1.0.0"]) != 0 {
		t.Fatalf("fresh release/v1.0.0 must not be in merged json, got %+v", parsed.Merged)
	}
	if !strings.Contains(strings.Join(parsed.Active["release"], ","), "release/v0.9.0") {
		t.Fatalf("active field must preserve plain branch names, got %+v", parsed.Active)
	}
}
