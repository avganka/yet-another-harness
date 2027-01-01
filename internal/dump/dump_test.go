package dump

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yah/internal/core"
)

func readTarGzEntries(t *testing.T, archivePath string) map[string]string {
	t.Helper()
	f, err := os.Open(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[hdr.Name] = string(data)
	}
	return out
}

func TestCreateBuildsRedactedArchive(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	dir := t.TempDir()

	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"routine_checks":["go test ./..."]}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, ".env.local"), []byte("APP_SECRET=my_local_super_secret_42\n"), 0o600)
	_, _ = git.Run(ctx, dir, "add", ".yah.json")
	if _, err := git.Run(ctx, dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}

	store := core.NewFileStateStore(git)
	stPath, err := store.StatePath(ctx, dir, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveAtomic(stPath, core.FlowState{
		Stage:  "changes",
		Fixes:  1,
		Token:  "internal_dispatch_token_must_not_appear",
		Ticket: "APP-42",
	}); err != nil {
		t.Fatal(err)
	}

	// Metrics with both target slug and another slug.
	commonDir, err := core.GitCommonDir(ctx, git, dir)
	if err != nil {
		t.Fatal(err)
	}
	metrics := `{"ts":1,"slug":"demo","event":"accepted","note":"ghp_1234567890abcdefghijklmnopqrstuvwxyz1234"}` + "\n" +
		`{"ts":2,"slug":"other","event":"merged"}` + "\n"
	_ = os.WriteFile(filepath.Join(commonDir, "yah-metrics.jsonl"), []byte(metrics), 0o644)

	// Saved prompt containing a .env.local secret.
	gitDir, err := git.Run(ctx, dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(gitDir, "orca-demo-builder-prompt.md"),
		[]byte("Prompt with secret my_local_super_secret_42 and Authorization: Bearer super_secret_jwt\n"), 0o644)
	_ = os.WriteFile(filepath.Join(gitDir, "yah-demo-builder-r1-prompt.md"), []byte("Round 1 prompt\n"), 0o600)
	_ = os.WriteFile(filepath.Join(gitDir, "yah-demo-builder-r2-prompt.md"), []byte("Round 2 prompt\n"), 0o600)

	// Feature artifact.
	artDir := filepath.Join(dir, "docs", "features", "demo")
	_ = os.MkdirAll(artDir, 0o755)
	_ = os.WriteFile(filepath.Join(artDir, "spec.md"), []byte("# Spec\n"), 0o644)

	outDir := t.TempDir()
	res, err := Create(ctx, git, store, Options{
		Root:          dir,
		Slug:          "demo",
		OutputPath:    outDir,
		WithArtifacts: true,
		Now:           func() time.Time { return time.Date(2026, 12, 28, 16, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if res.SizeBytes == 0 || !strings.HasSuffix(res.ArchivePath, "yah-dump-demo-20261228-160000.tar.gz") {
		t.Fatalf("unexpected result: %+v", res)
	}

	entries := readTarGzEntries(t, res.ArchivePath)

	stateJSON, ok := entries["dump-demo/state.json"]
	if !ok {
		t.Fatalf("missing state.json in archive, got keys %v", res.Files)
	}
	if strings.Contains(stateJSON, "internal_dispatch_token_must_not_appear") {
		t.Fatalf("dispatch token must never appear in dumped state.json")
	}

	metricsOut := entries["dump-demo/metrics.jsonl"]
	if strings.Contains(metricsOut, `"other"`) {
		t.Fatalf("metrics should be filtered to target slug, got %q", metricsOut)
	}
	if strings.Contains(metricsOut, "ghp_") || !strings.Contains(metricsOut, "***") {
		t.Fatalf("github token in metrics must be redacted, got %q", metricsOut)
	}

	promptOut := entries["dump-demo/prompts/orca-demo-builder-prompt.md"]
	if strings.Contains(promptOut, "my_local_super_secret_42") || strings.Contains(promptOut, "super_secret_jwt") {
		t.Fatalf("secrets in prompt must be redacted, got %q", promptOut)
	}
	if !strings.Contains(promptOut, "Authorization: Bearer ***") {
		t.Fatalf("expected masked Authorization header, got %q", promptOut)
	}
	if entries["dump-demo/prompts/yah-demo-builder-r1-prompt.md"] != "Round 1 prompt\n" ||
		entries["dump-demo/prompts/yah-demo-builder-r2-prompt.md"] != "Round 2 prompt\n" {
		t.Fatalf("expected versioned yah prompt files in dump archive")
	}

	if _, ok := entries["dump-demo/artifacts/spec.md"]; !ok {
		t.Fatalf("expected spec.md when WithArtifacts=true")
	}

	// Missing slug must return an error instead of creating an empty archive.
	if _, err := Create(ctx, git, store, Options{Root: dir, Slug: "does-not-exist", OutputPath: outDir}); err == nil {
		t.Fatalf("expected error for unknown slug")
	}
}
