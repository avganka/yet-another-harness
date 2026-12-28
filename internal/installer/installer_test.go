package installer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func initGitProject(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git := core.NewExecGitRunner()
	ctx := context.Background()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644)
	_, _ = git.Run(ctx, dir, "add", ".")
	_, _ = git.Run(ctx, dir, "commit", "-m", "init")
	return dir
}

func TestInstallProfilesAndZeroPythonFiles(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()

	// minimal
	minDir := initGitProject(t, filepath.Join(t.TempDir(), "min"))
	var out bytes.Buffer
	if err := Run(ctx, git, Options{Target: minDir, Profile: "minimal", Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("minimal install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(minDir, ".agents/skills/planner/SKILL.md")); err != nil {
		t.Fatalf("minimal missing planner skill")
	}
	if _, err := os.Stat(filepath.Join(minDir, ".agents/skills/ui-design/SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("minimal must not install ui-design")
	}
	if _, err := os.Stat(filepath.Join(minDir, "docs/agent-workflow/flow.py")); !os.IsNotExist(err) {
		t.Fatalf("must not install any .py files")
	}

	// standard (default)
	stdDir := initGitProject(t, filepath.Join(t.TempDir(), "std"))
	out.Reset()
	if err := Run(ctx, git, Options{Target: stdDir, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("standard install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stdDir, ".agents/skills/ui-design/SKILL.md")); err != nil {
		t.Fatalf("standard missing ui-design")
	}
	if _, err := os.Stat(filepath.Join(stdDir, "docs/agent-workflow/workspace-services-guide.md")); !os.IsNotExist(err) {
		t.Fatalf("standard must not install workspace-services-guide.md")
	}

	// full / --workspace
	wsDir := initGitProject(t, filepath.Join(t.TempDir(), "ws"))
	out.Reset()
	if err := Run(ctx, git, Options{Target: wsDir, WorkspaceMode: true, WithHooks: true, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("workspace install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "docs/agent-workflow/workspace-services-guide.md")); err != nil {
		t.Fatalf("workspace install should auto-select full profile")
	}
	if _, err := os.Stat(filepath.Join(wsDir, "workspace.json")); err != nil {
		t.Fatalf("workspace install missing workspace.json")
	}
}

func TestInstallAutoCommitPreservesUnrelatedChangesAndSupportsNoCommit(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	dir := initGitProject(t, filepath.Join(t.TempDir(), "proj"))

	// Create an unrelated modified file before install.
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("user wip\n"), 0o644)
	var out bytes.Buffer
	if err := Run(ctx, git, Options{Target: dir, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("install failed: %v", err)
	}
	if !strings.Contains(out.String(), "Автокоммит —") {
		t.Fatalf("expected auto-commit notice, got:\n%s", out.String())
	}
	// Unrelated README.md must remain dirty in working tree (not committed!).
	st, _ := git.Run(ctx, dir, "status", "--porcelain", "README.md")
	if strings.TrimSpace(st) == "" {
		t.Fatalf("unrelated README.md should not have been committed")
	}
	// Managed files must be clean!
	stManaged, _ := git.Run(ctx, dir, "status", "--porcelain", "docs/agent-workflow", ".agents")
	if strings.TrimSpace(stManaged) != "" {
		t.Fatalf("managed files should be committed cleanly, got:\n%s", stManaged)
	}

	// Verify --no-commit skips committing.
	dir2 := initGitProject(t, filepath.Join(t.TempDir(), "proj2"))
	out.Reset()
	if err := Run(ctx, git, Options{Target: dir2, NoCommit: true, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Автокоммит") {
		t.Fatalf("--no-commit must not auto-commit")
	}
}

func TestUpgradeFromLegacyPythonHarnessRemovesUntouchedPyAndKeepsCustom(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	dir := initGitProject(t, filepath.Join(t.TempDir(), "legacy"))

	wfDir := filepath.Join(dir, "docs", "agent-workflow")
	_ = os.MkdirAll(wfDir, 0o755)
	legacyFlow := []byte("# legacy flow.py\n")
	_ = os.WriteFile(filepath.Join(wfDir, "flow.py"), legacyFlow, 0o644)
	_ = os.WriteFile(filepath.Join(wfDir, "gates.py"), []byte("# user customized gates.py\n"), 0o644)
	// Legacy manifest records the original untouched flow.py hash (and a different original hash for gates.py).
	manifest := core.BytesDigest(legacyFlow) + " docs/agent-workflow/flow.py\n" +
		core.BytesDigest([]byte("# original gates.py\n")) + " docs/agent-workflow/gates.py\n"
	_ = os.WriteFile(filepath.Join(wfDir, "installed-files.txt"), []byte(manifest), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Custom AGENTS\n"), 0o644)

	var out bytes.Buffer
	if err := Run(ctx, git, Options{Target: dir, Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("upgrade install failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wfDir, "flow.py")); !os.IsNotExist(err) {
		t.Fatalf("untouched legacy flow.py should have been removed during upgrade")
	}
	if _, err := os.Stat(filepath.Join(wfDir, "gates.py")); err != nil {
		t.Fatalf("hand-modified gates.py must be preserved during upgrade")
	}
	agentsBytes, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if string(agentsBytes) != "# Custom AGENTS\n" {
		t.Fatalf("existing AGENTS.md must be preserved")
	}
}

func TestSyncRequiresInstalledHarness(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	err := Sync(context.Background(), nil, SyncOptions{
		Target:   dir,
		NoCommit: true,
		Stdout:   &buf,
		Stderr:   &buf,
	})
	if err == nil || !strings.Contains(err.Error(), "Харнесс не установлен") {
		t.Fatalf("expected not-installed error, got: %v", err)
	}
}

func TestSyncPreservesMinimalProfile(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	if err := Run(context.Background(), nil, Options{
		Target:   dir,
		Profile:  "minimal",
		NoCommit: true,
		Stdout:   &buf,
		Stderr:   &buf,
	}); err != nil {
		t.Fatalf("initial minimal install failed: %v", err)
	}
	buf.Reset()
	if err := Sync(context.Background(), nil, SyncOptions{
		Target:   dir,
		NoCommit: true,
		Stdout:   &buf,
		Stderr:   &buf,
	}); err != nil {
		t.Fatalf("Sync failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "docs", "agent-workflow", "ADR-FORMAT.md")); err == nil {
		t.Fatalf("Sync should have preserved minimal profile and not added standard-only ADR-FORMAT.md")
	}
}
