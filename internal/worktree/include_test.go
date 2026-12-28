package worktree

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func initTestRepoWithWorktree(t *testing.T) (core.GitRunner, string, string) {
	t.Helper()
	ctx := context.Background()
	git := core.NewExecGitRunner()
	base := t.TempDir()
	mainDir := filepath.Join(base, "main")
	wtDir := filepath.Join(base, "wt-feat")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, mainDir, args...); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(mainDir, ".gitignore"), []byte(".env.local\nconfig/*.properties\n*.keystore\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mainDir, "README.md"), []byte("# demo\n"), 0o644)
	_, _ = git.Run(ctx, mainDir, "add", ".gitignore", "README.md")
	if _, err := git.Run(ctx, mainDir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, mainDir, "worktree", "add", "--quiet", "-b", "feat/demo", wtDir, "main"); err != nil {
		t.Fatal(err)
	}
	return git, mainDir, wtDir
}

func TestCopyIncludedFilesCopiesMatchedAndHonorsNegation(t *testing.T) {
	ctx := context.Background()
	git, mainDir, wtDir := initTestRepoWithWorktree(t)

	// Configure .worktreeinclude with gitignore syntax including negation.
	include := ".env.local\nconfig/local.properties\n*.keystore\n!skip.keystore\n"
	_ = os.WriteFile(filepath.Join(mainDir, IncludeFileName), []byte(include), 0o644)
	_ = os.WriteFile(filepath.Join(mainDir, ".env.local"), []byte("API_URL=http://localhost\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(mainDir, "config"), 0o755)
	_ = os.WriteFile(filepath.Join(mainDir, "config", "local.properties"), []byte("sdk.dir=/tmp/sdk\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mainDir, "release.keystore"), []byte("KEYDATA"), 0o600)
	_ = os.WriteFile(filepath.Join(mainDir, "skip.keystore"), []byte("SKIP"), 0o600)

	// Pre-create one destination file to ensure CopyIncludedFiles never overwrites existing files.
	_ = os.WriteFile(filepath.Join(wtDir, "release.keystore"), []byte("CUSTOM"), 0o600)

	copied, err := CopyIncludedFiles(ctx, git, mainDir, wtDir)
	if err != nil {
		t.Fatalf("CopyIncludedFiles: %v", err)
	}
	if len(copied) != 2 || copied[0] != ".env.local" || copied[1] != "config/local.properties" {
		t.Fatalf("unexpected copied files: %v", copied)
	}
	gotEnv, err := os.ReadFile(filepath.Join(wtDir, ".env.local"))
	if err != nil || string(gotEnv) != "API_URL=http://localhost\n" {
		t.Fatalf(".env.local mismatch: %q err=%v", string(gotEnv), err)
	}
	gotProps, err := os.ReadFile(filepath.Join(wtDir, "config", "local.properties"))
	if err != nil || string(gotProps) != "sdk.dir=/tmp/sdk\n" {
		t.Fatalf("config/local.properties mismatch: %q err=%v", string(gotProps), err)
	}
	gotKeystore, err := os.ReadFile(filepath.Join(wtDir, "release.keystore"))
	if err != nil || string(gotKeystore) != "CUSTOM" {
		t.Fatalf("existing release.keystore must not be overwritten, got %q", string(gotKeystore))
	}
	if _, err := os.Stat(filepath.Join(wtDir, "skip.keystore")); !os.IsNotExist(err) {
		t.Fatalf("negated skip.keystore must not be copied")
	}

	// Second call is idempotent and copies nothing new.
	copiedAgain, err := CopyIncludedFiles(ctx, git, mainDir, wtDir)
	if err != nil {
		t.Fatalf("second CopyIncludedFiles: %v", err)
	}
	if len(copiedAgain) != 0 {
		t.Fatalf("expected 0 copied on retry, got %v", copiedAgain)
	}
}

func TestPurgeDisposableIgnoredRemovesUnmodifiedIncludedAndPreservesEdited(t *testing.T) {
	ctx := context.Background()
	git, mainDir, wtDir := initTestRepoWithWorktree(t)

	_ = os.WriteFile(filepath.Join(mainDir, IncludeFileName), []byte(".env.local\nconfig/local.properties\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mainDir, ".env.local"), []byte("A=1\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(mainDir, "config"), 0o755)
	_ = os.WriteFile(filepath.Join(mainDir, "config", "local.properties"), []byte("k=v\n"), 0o644)

	if _, err := CopyIncludedFiles(ctx, git, mainDir, wtDir); err != nil {
		t.Fatalf("CopyIncludedFiles: %v", err)
	}
	// User edits .env.local inside worktree, leaves config/local.properties untouched.
	_ = os.WriteFile(filepath.Join(wtDir, ".env.local"), []byte("A=2\n"), 0o644)

	remaining, err := PurgeDisposableIgnored(ctx, git, wtDir)
	if err != nil {
		t.Fatalf("PurgeDisposableIgnored: %v", err)
	}
	if len(remaining) != 1 || remaining[0] != ".env.local" {
		t.Fatalf("expected only edited .env.local remaining, got %v", remaining)
	}
	if _, err := os.Stat(filepath.Join(wtDir, "config", "local.properties")); !os.IsNotExist(err) {
		t.Fatalf("unmodified copied file should be removed during cleanup")
	}
	if _, err := os.Stat(filepath.Join(wtDir, "config")); !os.IsNotExist(err) {
		t.Fatalf("empty parent directory of removed included file should be pruned")
	}
}
