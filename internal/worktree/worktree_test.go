package worktree

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func TestPurgeDisposableIgnoredRemovesCacheAndKeepsEnv(t *testing.T) {
	dir := t.TempDir()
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
	_ = os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("node_modules/\ndist/\n__pycache__/\n.env\n*.tsbuildinfo\n"), 0o644)
	_, _ = git.Run(ctx, dir, "add", ".gitignore")
	_, _ = git.Run(ctx, dir, "commit", "-m", "init")

	// Create disposable ignored artifacts + valuable ignored .env.
	_ = os.MkdirAll(filepath.Join(dir, "node_modules", "foo"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "node_modules", "foo", "index.js"), []byte("1"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "dist"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "dist", "bundle.js"), []byte("1"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "tsconfig.tsbuildinfo"), []byte("{}"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=1\n"), 0o644)

	remaining, err := PurgeDisposableIgnored(ctx, git, dir)
	if err != nil {
		t.Fatalf("PurgeDisposableIgnored: %v", err)
	}
	if len(remaining) != 1 || remaining[0] != ".env" {
		t.Fatalf("expected only .env remaining, got %v", remaining)
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("node_modules should be removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "dist")); !os.IsNotExist(err) {
		t.Fatalf("dist should be removed")
	}
	if _, err := os.Stat(filepath.Join(dir, ".env")); err != nil {
		t.Fatalf(".env must be preserved")
	}
}
