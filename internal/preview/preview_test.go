package preview

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func initPreviewRepo(t *testing.T, dir string, files map[string]string) string {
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
	for rel, body := range files {
		full := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(body), 0o644)
	}
	_, _ = git.Run(ctx, dir, "add", ".")
	_, _ = git.Run(ctx, dir, "commit", "-m", "init")
	return resolveClean(dir)
}

func TestResolvePreviewCommandStrategies(t *testing.T) {
	// 1. Explicit preview_command in .orca-gates.json takes priority.
	d1 := t.TempDir()
	_ = os.WriteFile(filepath.Join(d1, ".orca-gates.json"), []byte(`{"preview_command":"custom --port {port}","preview_url":"http://127.0.0.1:{port}/app","preview_ready_timeout":15}`), 0o644)
	cmd, u, timeout, err := ResolvePreviewCommand(d1, 4123, nil)
	if err != nil || cmd != "custom --port 4123" || u != "http://127.0.0.1:4123/app" || timeout != 15 {
		t.Fatalf("unexpected explicit config: cmd=%q url=%q timeout=%d err=%v", cmd, u, timeout, err)
	}

	// 2. Vite project with pnpm lockfile.
	d2 := t.TempDir()
	_ = os.WriteFile(filepath.Join(d2, "package.json"), []byte(`{"scripts":{"dev":"vite"}}`), 0o644)
	_ = os.WriteFile(filepath.Join(d2, "pnpm-lock.yaml"), []byte("lockfileVersion: 9\n"), 0o644)
	cmd, _, _, err = ResolvePreviewCommand(d2, 5173, nil)
	if err != nil || !strings.Contains(cmd, "pnpm run dev --port 5173 --host 127.0.0.1 --strictPort") {
		t.Fatalf("unexpected vite/pnpm cmd: %q err=%v", cmd, err)
	}

	// 3. Static index.html uses built-in preview serve (ZERO python3!).
	d3 := t.TempDir()
	_ = os.WriteFile(filepath.Join(d3, "index.html"), []byte("<h1>Hi</h1>"), 0o644)
	cmd, _, _, err = ResolvePreviewCommand(d3, 8081, nil)
	if err != nil || strings.Contains(cmd, "python3") || !strings.Contains(cmd, "preview serve --port 8081") {
		t.Fatalf("expected zero-python static preview command, got %q (err=%v)", cmd, err)
	}
}

func TestPreviewStartReuseStatusAndStopLifecycle(t *testing.T) {
	base := t.TempDir()
	mainDir := initPreviewRepo(t, filepath.Join(base, "app-main"), map[string]string{
		"package.json": `{"name":"demo"}`,
		// Tiny shell HTTP responder using Go itself via a one-line custom preview_command:
		".orca-gates.json": `{"preview_command":"python3 -m http.server {port} --bind 127.0.0.1","preview_ready_timeout":10}`,
		"index.html":       "<h1>Preview OK</h1>",
	})
	// Simulate node_modules in main checkout so worktree symlinks it and cleans up on Stop!
	_ = os.MkdirAll(filepath.Join(mainDir, "node_modules", "pkg"), 0o755)

	git := core.NewExecGitRunner()
	ctx := context.Background()
	wtDir := filepath.Join(base, "app-wt")
	if _, err := git.Run(ctx, mainDir, "worktree", "add", "-b", "feature/ui", wtDir); err != nil {
		t.Fatal(err)
	}

	var openedURLs []string
	fakeOpen := func(_ context.Context, _, url, existingID string) (bool, string, string) {
		openedURLs = append(openedURLs, url)
		if existingID != "" {
			return true, existingID, ""
		}
		return true, "page-1", ""
	}

	res1, err := Start(ctx, git, nil, wtDir, "ui", &core.FlowState{}, "", true, fakeOpen)
	if err != nil {
		t.Fatalf("preview.Start 1: %v", err)
	}
	defer StopAll(wtDir)

	previews1 := res1["previews"].(map[string]any)
	entry1 := previews1[filepath.Base(resolveClean(wtDir))].(map[string]any)
	if entry1["reused"] != false || entry1["symlinked_node_modules"] != true || entry1["browser_page_id"] != "page-1" {
		t.Fatalf("unexpected first start result: %+v", entry1)
	}
	urlStr := entry1["url"].(string)
	resp, err := http.Get(urlStr)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("expected live preview HTTP 200 at %s, err=%v", urlStr, err)
	}
	_ = resp.Body.Close()

	// Second Start reuses running server and browser page ID.
	res2, err := Start(ctx, git, nil, wtDir, "ui", &core.FlowState{}, "", true, fakeOpen)
	if err != nil {
		t.Fatalf("preview.Start 2: %v", err)
	}
	entry2 := res2["previews"].(map[string]any)[filepath.Base(resolveClean(wtDir))].(map[string]any)
	if entry2["reused"] != true || entry2["browser_page_id"] != "page-1" {
		t.Fatalf("expected reused preview, got %+v", entry2)
	}

	// Status shows live preview.
	st := Status(wtDir, "ui")
	if len(st) != 1 {
		t.Fatalf("expected 1 active preview in status, got %v", st)
	}

	// Stop terminates server and removes temporary node_modules symlink.
	stopped := Stop(wtDir, "ui", "")
	stoppedMap := stopped["stopped"].(map[string]any)
	info := stoppedMap[filepath.Base(resolveClean(wtDir))].(map[string]any)
	if info["stopped"] != true || info["removed_symlink"] != true {
		t.Fatalf("expected stopped=true and removed_symlink=true, got %+v", info)
	}
	if _, err := os.Lstat(filepath.Join(wtDir, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("expected temporary node_modules symlink to be removed")
	}
}
