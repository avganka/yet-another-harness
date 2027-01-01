package worktree

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"yah/internal/core"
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

	// Configure .worktreeinclude with exact literal paths, globs, and negation.
	include := ".env.local\nconfig/local.properties\nrelease.keystore\n*.keystore\n!skip.keystore\n"
	_ = os.WriteFile(filepath.Join(mainDir, IncludeFileName), []byte(include), 0o644)
	_ = os.WriteFile(filepath.Join(mainDir, ".env.local"), []byte("API_URL=http://localhost\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(mainDir, "config"), 0o755)
	_ = os.WriteFile(filepath.Join(mainDir, "config", "local.properties"), []byte("sdk.dir=/tmp/sdk\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mainDir, "release.keystore"), []byte("KEYDATA"), 0o600)
	_ = os.WriteFile(filepath.Join(mainDir, "other.keystore"), []byte("OTHER"), 0o600)
	_ = os.WriteFile(filepath.Join(mainDir, "skip.keystore"), []byte("SKIP"), 0o600)

	copied, err := CopyIncludedFiles(ctx, git, mainDir, wtDir)
	if err != nil {
		t.Fatalf("CopyIncludedFiles: %v", err)
	}
	if len(copied) != 3 || copied[0] != ".env.local" || copied[1] != "config/local.properties" || copied[2] != "release.keystore" {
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
	if err != nil || string(gotKeystore) != "KEYDATA" {
		t.Fatalf("exact literal release.keystore must be copied, got %q err=%v", string(gotKeystore), err)
	}
	if _, err := os.Stat(filepath.Join(wtDir, "other.keystore")); !os.IsNotExist(err) {
		t.Fatalf("glob-matched secret other.keystore must be filtered out")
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

func TestIncludedPathsFiltersGlobSecretsAndBasenameBypass(t *testing.T) {
	ctx := context.Background()
	git, mainDir, wtDir := initTestRepoWithWorktree(t)

	include := "*\nconfig/**\n.secrets/*\n.aws/*\nconfig.json\nmain.go\nsub/.env.local\n"
	_ = os.WriteFile(filepath.Join(mainDir, IncludeFileName), []byte(include), 0o644)

	files := map[string]string{
		"notes.txt":           "ok\n",
		"config/app.yaml":     "ok\n",
		"config/secrets.yaml": "secret\n",
		".secrets/main.go":    "package secrets\n",
		".aws/credentials":    "aws\n",
		".docker/config.json": "docker\n",
		"sub/.env.local":      "SUB=1\n",
	}
	for rel, content := range files {
		full := filepath.Join(mainDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, err := IncludedPaths(ctx, git, mainDir)
	if err != nil {
		t.Fatalf("IncludedPaths: %v", err)
	}
	want := []string{".gitignore", "README.md", "config/app.yaml", "notes.txt", "sub/.env.local"}
	if len(got) != len(want) {
		t.Fatalf("IncludedPaths = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("IncludedPaths[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}

	copied, err := CopyIncludedFiles(ctx, git, mainDir, wtDir)
	if err != nil {
		t.Fatalf("CopyIncludedFiles: %v", err)
	}
	// README.md already exists in wtDir from git worktree add.
	wantCopied := []string{"config/app.yaml", "notes.txt", "sub/.env.local"}
	if len(copied) != len(wantCopied) {
		t.Fatalf("CopyIncludedFiles = %v, want %v", copied, wantCopied)
	}
	for i := range wantCopied {
		if copied[i] != wantCopied[i] {
			t.Fatalf("copied[%d] = %q, want %q (full: %v)", i, copied[i], wantCopied[i], copied)
		}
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
