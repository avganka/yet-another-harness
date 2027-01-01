package installer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"yah/internal/core"
)

func TestDetectAndEnsureWorktreeInclude(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{".env", ".env.local", ".npmrc", "local.properties", ".dev.vars"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("SECRET=123\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Verify DetectWorktreeIncludeHints does not read file contents (0o000 file still detected).
	if err := os.Chmod(filepath.Join(dir, ".env"), 0o000); err == nil {
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, ".env"), 0o600) })
	}

	hints := DetectWorktreeIncludeHints(dir)
	for _, want := range []string{".env", ".env.local", ".npmrc", "local.properties", ".dev.vars"} {
		if !slices.Contains(hints, want) {
			t.Fatalf("expected %s in DetectWorktreeIncludeHints, got %v", want, hints)
		}
	}

	created, err := EnsureWorktreeInclude(dir, []string{" .env ", "", ".env", ".env.local", "   "})
	if err != nil {
		t.Fatalf("EnsureWorktreeInclude: %v", err)
	}
	if !created {
		t.Fatalf("expected created=true")
	}
	data, err := os.ReadFile(filepath.Join(dir, ".worktreeinclude"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != ".env\n.env.local\n" {
		t.Fatalf("unexpected .worktreeinclude content: %q", string(data))
	}

	// Never overwrite existing .worktreeinclude.
	if err := os.WriteFile(filepath.Join(dir, ".worktreeinclude"), []byte("# custom\n.env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	created, err = EnsureWorktreeInclude(dir, []string{".npmrc"})
	if err != nil {
		t.Fatalf("EnsureWorktreeInclude existing: %v", err)
	}
	if created {
		t.Fatalf("expected created=false when .worktreeinclude already exists")
	}
	after, _ := os.ReadFile(filepath.Join(dir, ".worktreeinclude"))
	if string(after) != "# custom\n.env\n" {
		t.Fatalf("existing .worktreeinclude was overwritten: %q", string(after))
	}
}

func TestInspectAndEnsureClaudeBridge(t *testing.T) {
	// 1. Absent -> created.
	dir1 := t.TempDir()
	st, err := InspectClaudeBridge(dir1)
	if err != nil || st != ClaudeBridgeAbsent {
		t.Fatalf("expected absent, got %q err=%v", st, err)
	}
	touched, action, err := EnsureClaudeBridge(dir1)
	if err != nil || !touched || action != "created" {
		t.Fatalf("EnsureClaudeBridge absent: touched=%v action=%q err=%v", touched, action, err)
	}
	data, _ := os.ReadFile(filepath.Join(dir1, "CLAUDE.md"))
	if string(data) != "@AGENTS.md\n" {
		t.Fatalf("unexpected CLAUDE.md: %q", string(data))
	}
	st, err = InspectClaudeBridge(dir1)
	if err != nil || st != ClaudeBridgeConnected {
		t.Fatalf("expected connected after create, got %q err=%v", st, err)
	}

	// 2. Connected with BOM, spaces, CRLF -> idempotent no-op.
	dir2 := t.TempDir()
	orig := "\xef\xbb\xbf# Project\r\n  @AGENTS.md  \r\nKeep this\r\n"
	if err := os.WriteFile(filepath.Join(dir2, "CLAUDE.md"), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err = InspectClaudeBridge(dir2)
	if err != nil || st != ClaudeBridgeConnected {
		t.Fatalf("expected connected with BOM/CRLF, got %q err=%v", st, err)
	}
	touched, action, err = EnsureClaudeBridge(dir2)
	if err != nil || touched || action != "already_connected" {
		t.Fatalf("expected no-op, got touched=%v action=%q err=%v", touched, action, err)
	}
	after, _ := os.ReadFile(filepath.Join(dir2, "CLAUDE.md"))
	if string(after) != orig {
		t.Fatalf("connected CLAUDE.md was modified: %q", string(after))
	}

	// 3. Shadowing with UTF-8 BOM -> prepends @AGENTS.md preserving BOM and user text.
	dir3 := t.TempDir()
	userText := "\xef\xbb\xbf# Custom rules\nDo not delete me.\n"
	if err := os.WriteFile(filepath.Join(dir3, "CLAUDE.md"), []byte(userText), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err = InspectClaudeBridge(dir3)
	if err != nil || st != ClaudeBridgeShadowing {
		t.Fatalf("expected shadowing, got %q err=%v", st, err)
	}
	touched, action, err = EnsureClaudeBridge(dir3)
	if err != nil || !touched || action != "prepended" {
		t.Fatalf("expected prepended, got touched=%v action=%q err=%v", touched, action, err)
	}
	after3, _ := os.ReadFile(filepath.Join(dir3, "CLAUDE.md"))
	want3 := "\xef\xbb\xbf@AGENTS.md\n\n# Custom rules\nDo not delete me.\n"
	if string(after3) != want3 {
		t.Fatalf("unexpected prepended CLAUDE.md:\ngot:  %q\nwant: %q", string(after3), want3)
	}
	st, _ = InspectClaudeBridge(dir3)
	if st != ClaudeBridgeConnected {
		t.Fatalf("expected connected after prepend, got %q", st)
	}

	// 4. Non-regular (directory) -> error without write.
	dir4 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir4, "CLAUDE.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err = InspectClaudeBridge(dir4)
	if err != nil || st != ClaudeBridgeNonRegular {
		t.Fatalf("expected non_regular, got %q err=%v", st, err)
	}
	if touched, _, err := EnsureClaudeBridge(dir4); err == nil || touched {
		t.Fatalf("expected error for non-regular CLAUDE.md, got touched=%v err=%v", touched, err)
	}
}

func TestInstallRunDoesNotCreateOptInFilesAndPrintsHints(t *testing.T) {
	dir := t.TempDir()
	git := core.NewExecGitRunner()
	ctx := context.Background()
	if _, err := git.Run(ctx, dir, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("TOKEN=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("# My Claude Rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Run(ctx, git, Options{
		Target:   dir,
		NoCommit: true,
		Stdout:   &out,
		Stderr:   &out,
	}); err != nil {
		t.Fatalf("installer.Run: %v", err)
	}

	if _, err := os.Lstat(filepath.Join(dir, ".worktreeinclude")); !os.IsNotExist(err) {
		t.Fatalf("installer.Run must not create .worktreeinclude")
	}
	claudeData, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	if string(claudeData) != "# My Claude Rules\n" {
		t.Fatalf("installer.Run must not modify CLAUDE.md, got %q", string(claudeData))
	}
	outStr := out.String()
	if !strings.Contains(outStr, ".worktreeinclude") || !strings.Contains(outStr, ".env") {
		t.Fatalf("expected .worktreeinclude hint with .env, got:\n%s", outStr)
	}
	if !strings.Contains(outStr, "CLAUDE.md") || !strings.Contains(outStr, "@AGENTS.md") {
		t.Fatalf("expected CLAUDE.md shadowing hint, got:\n%s", outStr)
	}

	// SyncWithReport also reports shadowing warning, and disappears after EnsureClaudeBridge.
	rep, err := SyncWithReport(ctx, git, SyncOptions{Target: dir, NoCommit: true, Yes: true, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatalf("SyncWithReport: %v", err)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "CLAUDE.md") {
		t.Fatalf("expected CLAUDE.md shadowing warning in SyncReport.Warnings, got %v", rep.Warnings)
	}

	if _, _, err := EnsureClaudeBridge(dir); err != nil {
		t.Fatal(err)
	}
	rep2, err := SyncWithReport(ctx, git, SyncOptions{Target: dir, NoCommit: true, Yes: true, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatalf("SyncWithReport 2: %v", err)
	}
	if strings.Contains(strings.Join(rep2.Warnings, "\n"), "CLAUDE.md") {
		t.Fatalf("expected CLAUDE.md warning to disappear after EnsureClaudeBridge, got %v", rep2.Warnings)
	}
}

func TestApplySyncUpgradeWorktreeIncludeAndClaudeBridge(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := ApplySyncUpgrade(dir, SyncUpgradeInput{
		CreateWorktreeInclude: []string{".env", ".npmrc"},
		EnableClaudeBridge:    true,
	})
	if err != nil {
		t.Fatalf("ApplySyncUpgrade: %v", err)
	}
	if !slices.Contains(res.RootTouched, ".worktreeinclude") {
		t.Fatalf("expected .worktreeinclude in RootTouched, got %v", res.RootTouched)
	}
	if !slices.Contains(res.RootTouched, "CLAUDE.md") {
		t.Fatalf("expected CLAUDE.md in RootTouched, got %v", res.RootTouched)
	}
}
