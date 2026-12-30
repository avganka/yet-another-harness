package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func TestSyncManagedAgentsBlock(t *testing.T) {
	dir := initGitProject(t, t.TempDir())
	git := core.NewExecGitRunner()
	ctx := context.Background()
	var buf bytes.Buffer
	if err := Run(ctx, git, Options{Target: dir, NoCommit: true, Stdout: &buf, Stderr: &buf}); err != nil {
		t.Fatal(err)
	}

	// Verify template AGENTS.md has markers.
	agentsPath := filepath.Join(dir, "AGENTS.md")
	initial, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(initial), AgentsStartMarker) || !strings.Contains(string(initial), AgentsEndMarker) {
		t.Fatalf("expected template AGENTS.md to contain markers, got:\n%s", string(initial))
	}

	// 1. Outdated managed block with custom header/footer must update only inner block.
	prefix := "# My Project Header\nKeep exact spacing:  \n\n"
	suffix := "\n\n## House Rules\n- Never touch prod.\n"
	custom := prefix + AgentsStartMarker + "\nold stale content\n" + AgentsEndMarker + suffix
	if err := os.WriteFile(agentsPath, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}

	// Dry-run must not modify AGENTS.md.
	buf.Reset()
	if _, err := SyncWithReport(ctx, git, SyncOptions{Target: dir, DryRun: true, NoCommit: true, Yes: true, Stdout: &buf, Stderr: &buf}); err != nil {
		t.Fatal(err)
	}
	afterDry, _ := os.ReadFile(agentsPath)
	if string(afterDry) != custom {
		t.Fatalf("dry-run modified AGENTS.md")
	}

	// Real sync updates managed block and commits it.
	buf.Reset()
	if _, err := SyncWithReport(ctx, git, SyncOptions{Target: dir, Yes: true, Stdout: &buf, Stderr: &buf}); err != nil {
		t.Fatal(err)
	}
	afterSync, _ := os.ReadFile(agentsPath)
	got := string(afterSync)
	if !strings.HasPrefix(got, prefix) || !strings.HasSuffix(got, suffix) {
		t.Fatalf("outer user text was altered:\n%q", got)
	}
	if strings.Contains(got, "old stale content") || !strings.Contains(got, "role-orchestrator.md") {
		t.Fatalf("managed block was not updated:\n%s", got)
	}

	// 2. Missing markers -> preserve file and emit hint.
	noMarkers := "# Custom AGENTS without markers\n"
	if err := os.WriteFile(agentsPath, []byte(noMarkers), 0o644); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	rep, err := SyncWithReport(ctx, git, SyncOptions{Target: dir, NoCommit: true, Yes: true, Stdout: &buf, Stderr: &buf})
	if err != nil {
		t.Fatal(err)
	}
	if gotNoMarkers, _ := os.ReadFile(agentsPath); string(gotNoMarkers) != noMarkers {
		t.Fatalf("AGENTS.md without markers was modified")
	}
	if !strings.Contains(strings.Join(rep.Hints, "\n"), AgentsStartMarker) {
		t.Fatalf("expected marker hint, got: %v", rep.Hints)
	}

	// 3. Broken/duplicate markers -> preserve file and emit warning.
	for _, broken := range []string{
		AgentsStartMarker + "\nmissing end\n",
		AgentsEndMarker + "\nreversed\n" + AgentsStartMarker,
		AgentsStartMarker + "\n" + AgentsStartMarker + "\n" + AgentsEndMarker,
	} {
		if err := os.WriteFile(agentsPath, []byte(broken), 0o644); err != nil {
			t.Fatal(err)
		}
		buf.Reset()
		rep, err := SyncWithReport(ctx, git, SyncOptions{Target: dir, NoCommit: true, Yes: true, Stdout: &buf, Stderr: &buf})
		if err != nil {
			t.Fatal(err)
		}
		if gotBroken, _ := os.ReadFile(agentsPath); string(gotBroken) != broken {
			t.Fatalf("broken-marker AGENTS.md was modified")
		}
		if len(rep.Warnings) == 0 {
			t.Fatalf("expected warning for broken markers in %q", broken)
		}
	}
}

func TestSyncLayer4WorkspaceMigrationAndAudit(t *testing.T) {
	wsDir := initGitProject(t, t.TempDir())
	apiDir := initGitProject(t, filepath.Join(wsDir, "repos", "api"))
	webDir := initGitProject(t, filepath.Join(wsDir, "repos", "web"))
	legacyDir := initGitProject(t, filepath.Join(wsDir, "repos", "legacy"))

	// Service api has no .yah.json; service web already overrides default_branch; legacy has unique branch in workspace.json.
	if err := os.WriteFile(filepath.Join(webDir, ".yah.json"), []byte(`{"git":{"default_branch":"develop"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = apiDir
	_ = legacyDir

	rootYah := `{
  "embedded_docs": true,
  "packs": [],
  "custom_flag": false,
  "big_id": 12345678901234567890,
  "git": {
    "finish_mode": "local-merge"
  }
}
`
	if err := os.WriteFile(filepath.Join(wsDir, ".yah.json"), []byte(rootYah), 0o644); err != nil {
		t.Fatal(err)
	}
	wsJSON := `{
  "version": 1,
  "default_branch": "trunk",
  "extra_num": 98765432109876543210,
  "extra_false": false,
  "extra_list": [],
  "repos": {
    "api": {"path": "repos/api", "default_branch": "trunk", "kind": "backend"},
    "web": {"path": "repos/web", "default_branch": "develop", "kind": "frontend"},
    "legacy": {"path": "repos/legacy", "default_branch": "release/v1", "kind": "backend"}
  }
}
`
	if err := os.WriteFile(filepath.Join(wsDir, "workspace.json"), []byte(wsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// Add a script with legacy CLI call and a secret .env file that must be ignored.
	if err := os.MkdirAll(filepath.Join(wsDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "scripts", "ci.sh"), []byte("#!/bin/sh\necho ok\nyah setup --target . # SECRET_TOKEN=xyz\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, ".env.local"), []byte("API_KEY=supersecret\nyah setup\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	git := core.NewExecGitRunner()
	ctx := context.Background()
	var buf bytes.Buffer
	rep, err := SyncWithReport(ctx, git, SyncOptions{Target: wsDir, Yes: true, Stdout: &buf, Stderr: &buf})
	if err != nil {
		t.Fatal(err)
	}

	// Check root .yah.json got git.default_branch == "trunk" and preserved unknown fields.
	yahBytes, err := os.ReadFile(filepath.Join(wsDir, ".yah.json"))
	if err != nil {
		t.Fatal(err)
	}
	yahStr := string(yahBytes)
	if !strings.Contains(yahStr, `"default_branch": "trunk"`) {
		t.Fatalf("expected git.default_branch=trunk in .yah.json, got:\n%s", yahStr)
	}
	if !strings.Contains(yahStr, `12345678901234567890`) || !strings.Contains(yahStr, `"custom_flag": false`) || !strings.Contains(yahStr, `"packs": []`) {
		t.Fatalf("unknown/false/empty-array fields were lost in .yah.json:\n%s", yahStr)
	}

	// Check workspace.json removed root & redundant service default_branch, kept unique legacy default_branch, preserved extra fields.
	wsBytes, err := os.ReadFile(filepath.Join(wsDir, "workspace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wsObj map[string]any
	if err := json.Unmarshal(wsBytes, &wsObj); err != nil {
		t.Fatal(err)
	}
	if _, exists := wsObj["default_branch"]; exists {
		t.Fatalf("expected root default_branch removed from workspace.json")
	}
	if !strings.Contains(string(wsBytes), `98765432109876543210`) || !strings.Contains(string(wsBytes), `"extra_false": false`) || !strings.Contains(string(wsBytes), `"extra_list": []`) {
		t.Fatalf("extra fields lost in workspace.json:\n%s", string(wsBytes))
	}
	reposMap := wsObj["repos"].(map[string]any)
	if _, hasAPI := reposMap["api"].(map[string]any)["default_branch"]; hasAPI {
		t.Fatalf("expected redundant api.default_branch removed")
	}
	if _, hasWeb := reposMap["web"].(map[string]any)["default_branch"]; hasWeb {
		t.Fatalf("expected redundant web.default_branch removed")
	}
	if gotLegacy := reposMap["legacy"].(map[string]any)["default_branch"]; gotLegacy != "release/v1" {
		t.Fatalf("expected unique legacy.default_branch preserved, got %v", gotLegacy)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "legacy") {
		t.Fatalf("expected warning for unique legacy default_branch, got: %v", rep.Warnings)
	}

	// Check legacy CLI audit found scripts/ci.sh:3 without leaking SECRET_TOKEN=xyz and ignored .env.local.
	if len(rep.LegacyCLI) != 1 || rep.LegacyCLI[0].Path != "scripts/ci.sh" || rep.LegacyCLI[0].Line != 3 {
		t.Fatalf("unexpected LegacyCLI hits: %+v", rep.LegacyCLI)
	}
	var summaryBuf bytes.Buffer
	PrintSyncSummary(ctx, git, rep, &summaryBuf)
	if strings.Contains(summaryBuf.String(), "SECRET_TOKEN") || strings.Contains(summaryBuf.String(), "supersecret") {
		t.Fatalf("summary leaked raw line content/secrets:\n%s", summaryBuf.String())
	}
	if !strings.Contains(summaryBuf.String(), "scripts/ci.sh:3") {
		t.Fatalf("expected scripts/ci.sh:3 in summary, got:\n%s", summaryBuf.String())
	}
}

func TestSyncConfigVersionAndSummaryOrder(t *testing.T) {
	dir := initGitProject(t, t.TempDir())
	git := core.NewExecGitRunner()
	ctx := context.Background()
	var buf bytes.Buffer
	if err := Run(ctx, git, Options{Target: dir, NoCommit: true, Stdout: &buf, Stderr: &buf}); err != nil {
		t.Fatal(err)
	}

	// Legacy project without git.branches has pending steps -> non-interactive sync must NOT bump config_version.
	buf.Reset()
	rep, err := SyncWithReport(ctx, git, SyncOptions{Target: dir, Yes: true, Stdout: &buf, Stderr: &buf})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.PendingSteps) == 0 {
		t.Fatalf("expected pending steps for legacy project")
	}
	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConfigVersion != 0 {
		t.Fatalf("expected config_version to stay 0 when pending steps exist in non-interactive sync, got %d", cfg.ConfigVersion)
	}

	// Configure all applicable steps manually -> 0 pending steps -> sync bumps config_version to CurrentConfigVersion.
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"embedded_docs":false,"routine_checks":["go vet ./...","go test ./..."],"council":{"members":[{"cli":"manual"}]},"git":{"branches":{"main":{"tags":"v*"},"feature":{"branch":"feature/{slug}","into":"main","default":true}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	rep, err = SyncWithReport(ctx, git, SyncOptions{
		Target:   dir,
		Yes:      true,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		Stdout:   &buf,
		Stderr:   &buf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.PendingSteps) != 0 {
		t.Fatalf("expected 0 pending steps, got %+v", rep.PendingSteps)
	}
	cfg, err = core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConfigVersion != core.CurrentConfigVersion {
		t.Fatalf("expected config_version=%d when 0 pending steps remain, got %d", core.CurrentConfigVersion, cfg.ConfigVersion)
	}

	// Verify Sync prints summary strictly after auto-commits and includes Delivery Autopilot header.
	// Reset config_version to 0 so Sync makes an auto-commit, and add ARCHITECTURE.md so only Delivery Autopilot hint remains.
	if err := os.WriteFile(filepath.Join(dir, "ARCHITECTURE.md"), []byte("# Arch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"embedded_docs":false,"routine_checks":["go test -race ./..."],"council":{"members":[{"cli":"manual"}]},"git":{"branches":{"main":{"tags":"v*"},"feature":{"branch":"feature/{slug}","into":"main","default":true}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := Sync(ctx, git, SyncOptions{
		Target:   dir,
		Yes:      true,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		Stdout:   &buf,
		Stderr:   &buf,
	}); err != nil {
		t.Fatal(err)
	}
	outStr := buf.String()
	commitIdx := strings.Index(outStr, "Автокоммит —")
	hintsIdx := strings.Index(outStr, "Опциональные настройки для этого проекта:")
	autoIdx := strings.Index(outStr, "Delivery Autopilot")
	if commitIdx < 0 || hintsIdx < 0 || autoIdx < 0 || !(commitIdx < hintsIdx && hintsIdx < autoIdx) {
		t.Fatalf("expected auto-commit before hints header and Delivery Autopilot, got:\n%s", outStr)
	}
}

func TestEmbeddedCleanupCommandRejectsUnsafePaths(t *testing.T) {
	dir := t.TempDir()
	safeRel := "docs/agent-workflow/ADR-FORMAT.md"
	safeAbs := filepath.Join(dir, filepath.FromSlash(safeRel))
	if err := os.MkdirAll(filepath.Dir(safeAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	safeData := []byte("safe\n")
	if err := os.WriteFile(safeAbs, safeData, 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := core.BytesDigest(safeData) + " " + safeRel + "\n" +
		core.BytesDigest(safeData) + " /etc/passwd\n" +
		core.BytesDigest(safeData) + " ../outside.txt\n" +
		core.BytesDigest(safeData) + " \\windows\\path\n"
	if err := os.WriteFile(filepath.Join(dir, "docs", "agent-workflow", "installed-files.txt"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := EmbeddedCleanupCommand(dir, true)
	if cmd != "git rm -- docs/agent-workflow/ADR-FORMAT.md" {
		t.Fatalf("expected only safe relative path in cleanup command, got: %q", cmd)
	}
}

func TestMigrateConfigVersionAndTrunkSuggestion(t *testing.T) {
	if !compatible("config_version", []byte("1")) || !compatible("config_version", []byte("0")) {
		t.Fatalf("expected compatible(config_version) to accept 0 and 1")
	}
	if compatible("config_version", []byte("-1")) || compatible("config_version", []byte(`"1"`)) {
		t.Fatalf("expected compatible(config_version) to reject negative or string")
	}

	dir := initGitProject(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// ConfigOnly: must NOT auto-add config_version.
	var out bytes.Buffer
	if err := Migrate(MigrationOptions{Target: dir, ConfigOnly: true}, &out); err != nil {
		t.Fatal(err)
	}
	var repOnly migrationReport
	if err := json.Unmarshal(out.Bytes(), &repOnly); err != nil {
		t.Fatal(err)
	}
	for _, f := range repOnly.AutoFields {
		if f == "config_version" {
			t.Fatalf("ConfigOnly migration must not auto-set config_version")
		}
	}

	// Full Migrate --plan: suggests git.branches even for trunk, sets config_version: 1.
	out.Reset()
	if err := Migrate(MigrationOptions{Target: dir}, &out); err != nil {
		t.Fatal(err)
	}
	var rep migrationReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Detected == nil || rep.Detected.Git == nil || rep.Detected.Git.RecommendedPreset != "trunk" {
		t.Fatalf("expected trunk preset detected, got %+v", rep.Detected)
	}
	if !strings.Contains(strings.Join(rep.AgentAnalyze, "\n"), "git.branches:") {
		t.Fatalf("expected git.branches suggestion even for trunk, got: %v", rep.AgentAnalyze)
	}
	if err := Migrate(MigrationOptions{Target: dir, Apply: rep.Fingerprint}, io.Discard); err != nil {
		t.Fatalf("Migrate --apply failed: %v", err)
	}

	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConfigVersion != core.CurrentConfigVersion {
		t.Fatalf("expected config_version=%d after migrate, got %d", core.CurrentConfigVersion, cfg.ConfigVersion)
	}

	// Idempotent: second --plan does not propose config_version again.
	out.Reset()
	if err := Migrate(MigrationOptions{Target: dir}, &out); err != nil {
		t.Fatal(err)
	}
	var rep2 migrationReport
	if err := json.Unmarshal(out.Bytes(), &rep2); err != nil {
		t.Fatal(err)
	}
	for _, f := range rep2.AutoFields {
		if f == "config_version" {
			t.Fatalf("second Migrate --plan must be idempotent for config_version")
		}
	}
}
