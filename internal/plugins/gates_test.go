package plugins

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yah/internal/core"
	"yah/internal/workspace"
)

func initRepo(t *testing.T, dir string, files map[string]string) (string, string) {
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
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := git.Run(ctx, dir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	sha, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return dir, sha
}

func commitFile(t *testing.T, dir, rel, content, msg string) string {
	t.Helper()
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	git := core.NewExecGitRunner()
	ctx := context.Background()
	if _, err := git.Run(ctx, dir, "add", rel); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", msg); err != nil {
		t.Fatal(err)
	}
	sha, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestSecretsGateCases(t *testing.T) {
	dir, base := initRepo(t, t.TempDir(), map[string]string{"app.go": "package app\n"})
	git := core.NewExecGitRunner()
	ctx := context.Background()

	// .env.example with allowed fake token passes.
	end1 := commitFile(t, dir, ".env.example", "AWS=AKIA1234567890ABCDEF # gate:allow-secret\n", "example")
	if err := CheckSecrets(ctx, git, dir, base, end1); err != nil {
		t.Fatalf("expected clean .env.example to pass, got %v", err)
	}

	// Real secret fails.
	end2 := commitFile(t, dir, "leak.txt", "token=AKIA1234567890ABCDEF\n", "leak")
	if err := CheckSecrets(ctx, git, dir, end1, end2); err == nil || !strings.Contains(err.Error(), "AWS access key") {
		t.Fatalf("expected AWS secret failure, got %v", err)
	}

	// Forbidden .env file fails.
	end3 := commitFile(t, dir, ".env.local", "FOO=bar\n", "env")
	if err := CheckSecrets(ctx, git, dir, end2, end3); err == nil || !strings.Contains(err.Error(), ".env.local") {
		t.Fatalf("expected forbidden .env.local failure, got %v", err)
	}

	// Deleting a previously committed secret file must NOT be blocked.
	if _, err := git.Run(ctx, dir, "rm", ".env.local"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "remove secret"); err != nil {
		t.Fatal(err)
	}
	end4, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSecrets(ctx, git, dir, end3, end4); err != nil {
		t.Fatalf("expected deleting .env.local to pass, got %v", err)
	}

	// Source file named secrets.go (including in secrets/) must pass.
	end5 := commitFile(t, dir, "src/secrets.go", "package src\n", "src-secrets")
	if err := CheckSecrets(ctx, git, dir, end4, end5); err != nil {
		t.Fatalf("expected src/secrets.go to pass, got %v", err)
	}
	end6 := commitFile(t, dir, "secrets/main.go", "package secrets\n", "secrets-dir-go")
	if err := CheckSecrets(ctx, git, dir, end5, end6); err != nil {
		t.Fatalf("expected secrets/main.go to pass, got %v", err)
	}

	// Context-aware and #20 secret paths must fail.
	prev := end6
	for _, secretRel := range []string{"secrets.yaml", "secrets/prod.yaml", ".secrets/main.go", "terraform.tfstate", ".kube/config"} {
		next := commitFile(t, dir, secretRel, "placeholder=1\n", "add "+secretRel)
		if err := CheckSecrets(ctx, git, dir, prev, next); err == nil || !strings.Contains(err.Error(), secretRel) {
			t.Fatalf("expected %s to fail CheckSecrets, got %v", secretRel, err)
		}
		prev = next
	}
}

func TestWriteZonesBuilderAndReviewer(t *testing.T) {
	dir, base := initRepo(t, t.TempDir(), map[string]string{
		"docs/features/demo/spec.md": "- Ревизия — 1\n",
		"src/app.go":                 "package app\n",
	})
	git := core.NewExecGitRunner()
	ctx := context.Background()
	scope := core.NewSingleRepoScope(dir, "main")

	specDigest, _, _ := core.FileDigest(filepath.Join(dir, "docs/features/demo/spec.md"))
	state := &core.FlowState{
		ZoneDigests: map[string]string{"docs/features/demo/spec.md": specDigest},
	}

	endClean := commitFile(t, dir, "src/app.go", "package app\n// ok\n", "code")
	if err := CheckWriteZones(ctx, git, scope, "demo", "builder", state, nil, base, endClean); err != nil {
		t.Fatalf("expected clean builder zone, got %v", err)
	}

	// Builder modifying spec.md fails.
	endBad := commitFile(t, dir, "docs/features/demo/spec.md", "- Ревизия — 2\n", "tamper")
	if err := CheckWriteZones(ctx, git, scope, "demo", "builder", state, nil, base, endBad); err == nil {
		t.Fatalf("expected builder write-zone violation")
	}

	// Reviewer dirtying code fails.
	if err := os.WriteFile(filepath.Join(dir, "src/app.go"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckWriteZones(ctx, git, scope, "demo", "reviewer", &core.FlowState{}, nil, base, endBad); err == nil {
		t.Fatalf("expected reviewer dirty code violation")
	}
	// Restore src/app.go, then test Reviewer creating an unauthorized file (summary.md) inside docs/features/demo/.
	_, _ = git.Run(ctx, dir, "checkout", "--", "src/app.go")
	_ = os.WriteFile(filepath.Join(dir, "docs/features/demo/summary.md"), []byte("unauthorized\n"), 0o644)
	if err := CheckWriteZones(ctx, git, scope, "demo", "reviewer", &core.FlowState{}, nil, base, endBad); err == nil {
		t.Fatalf("expected reviewer creating summary.md to be rejected")
	}
	_ = os.Remove(filepath.Join(dir, "docs/features/demo/summary.md"))
	// Reviewer creating only review.md passes.
	_ = os.WriteFile(filepath.Join(dir, "docs/features/demo/review.md"), []byte("# Review\n"), 0o644)
	if err := CheckWriteZones(ctx, git, scope, "demo", "reviewer", &core.FlowState{}, nil, base, endBad); err != nil {
		t.Fatalf("expected reviewer writing review.md to pass, got %v", err)
	}
}

func TestProjectGateAndExternalShellHooks(t *testing.T) {
	dir, base := initRepo(t, t.TempDir(), map[string]string{"app.go": "package app\n"})
	end := commitFile(t, dir, "app.go", "package app\n// v2\n", "v2")

	// Write .yah.json with routine check + external hooks (one appending prompt, one failing on warn, one failing hard).
	hookScript := filepath.Join(dir, "check.sh")
	scriptBody := `#!/usr/bin/env bash
input=$(cat)
echo "$input" > hook-stdin.json
echo '{"warnings":["custom warning"],"prompt_append":"EXTRA HOOK CONTEXT"}'
`
	if err := os.WriteFile(hookScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	cfgRaw := `{
		"routine_checks": ["true"],
		"timeout_seconds": 30,
		"hooks": {
			"validate_done": [
				{"matcher": "builder", "command": "./check.sh", "timeout": 10},
				{"matcher": "builder", "command": "echo warn-err >&2; exit 1", "on_error": "warn"}
			],
			"prompt_dynamic": [
				{"matcher": "builder", "command": "./check.sh"}
			]
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(cfgRaw), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	hctx := core.NewContext(dir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir, "main"), nil, cfg)
	if err := hctx.Register(NewProjectGatesPlugin()); err != nil {
		t.Fatal(err)
	}

	ev := &core.TransitionEvent{
		Slug:      "demo",
		Action:    "done",
		FromStage: "building",
		Role:      "builder",
		BaseSHA:   base,
		EndSHA:    end,
		State:     &core.FlowState{Fixes: 1},
	}
	if err := hctx.Hooks.EmitValidateDone(context.Background(), hctx, ev); err != nil {
		t.Fatalf("EmitValidateDone failed: %v", err)
	}
	if len(ev.Warnings) < 2 {
		t.Fatalf("expected warnings from stdout json + warn-mode failing hook, got %v", ev.Warnings)
	}
	if len(ev.PromptAppends) != 1 || ev.PromptAppends[0] != "EXTRA HOOK CONTEXT" {
		t.Fatalf("expected prompt_append captured, got %v", ev.PromptAppends)
	}
	stdinBytes, err := os.ReadFile(filepath.Join(dir, "hook-stdin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	if err := json.Unmarshal(stdinBytes, &sent); err != nil || sent["slug"] != "demo" || sent["event"] != "validate_done" {
		t.Fatalf("unexpected JSON stdin payload: %s", string(stdinBytes))
	}

	// Verify prompt_dynamic external hook injects PromptSection.
	pev := &core.PromptEvent{Role: "builder", Slug: "demo", Root: dir}
	if err := hctx.Hooks.EmitPromptDynamic(context.Background(), hctx, pev); err != nil {
		t.Fatalf("EmitPromptDynamic failed: %v", err)
	}
	if len(pev.DynamicSections) != 1 || pev.DynamicSections[0].Content != "EXTRA HOOK CONTEXT" {
		t.Fatalf("expected dynamic prompt section from external hook, got %+v", pev.DynamicSections)
	}
}

func TestReviewPolicyAndRepeatedRejection(t *testing.T) {
	dir := t.TempDir()
	specPath := filepath.Join(dir, "spec.md")
	reportPath := filepath.Join(dir, "review.md")

	spec := "# Spec\n- Ревизия — 1\n\n## Критерии приёмки\n- экспорт CSV работает\n- экранируются кавычки\n"
	report := `# Review
- Ревизия spec.md — 1
- Базовый SHA всей фичи — aaa1111
- Итоговый SHA кода — bbb2222
- Вердикт — нужны правки

## Spec
- spec.md:5 — проверено → выполнено
- spec.md:6 — кавычки не экранируются в файле csv.go:42
- Итог Spec — нужны правки по экранированию кавычек

## Standards
- Итог Standards — замечаний нет
`
	_ = os.WriteFile(specPath, []byte(spec), 0o644)
	_ = os.WriteFile(reportPath, []byte(report), 0o644)

	if err := CheckReview(reportPath, specPath); err != nil {
		t.Fatalf("CheckReview failed: %v", err)
	}
	issues1, err := ExtractReviewIssues(reportPath)
	if err != nil || len(issues1) != 1 {
		t.Fatalf("expected 1 issue, got %v (err=%v)", issues1, err)
	}
	// Rephrased with different line number still counts as repeated rejection.
	report2 := strings.ReplaceAll(report, "csv.go:42", "csv.go:88")
	_ = os.WriteFile(reportPath, []byte(report2), 0o644)
	issues2, _ := ExtractReviewIssues(reportPath)
	if !IsRepeatedRejection(issues1, issues2) {
		t.Fatalf("expected repeated rejection to be detected: %v vs %v", issues1, issues2)
	}
}

func TestFSObservationWorkspaceAndSingle(t *testing.T) {
	base := t.TempDir()
	wsDir, _ := initRepo(t, filepath.Join(base, "ws"), map[string]string{"README.md": "ws\n"})
	apiDir, _ := initRepo(t, filepath.Join(base, "api"), map[string]string{"internal/handler.go": "package internal\n"})
	webDir, _ := initRepo(t, filepath.Join(base, "web"), map[string]string{"src/App.tsx": "export default 1\n"})

	git := core.NewExecGitRunner()
	ctx := context.Background()
	_, _, _, _ = workspace.InitWorkspaceFile(wsDir, false)
	_, _ = workspace.AddRepo(ctx, git, wsDir, apiDir, workspace.AddRepoOptions{})
	_, _ = workspace.AddRepo(ctx, git, wsDir, webDir, workspace.AddRepoOptions{})
	_, _ = git.Run(ctx, wsDir, "add", ".")
	_, _ = git.Run(ctx, wsDir, "commit", "-m", "ws")

	reposState, roHeads, err := workspace.EnsureFeatureWorktrees(ctx, git, wsDir, "demo", []string{"api", "web"}, "feature/demo", nil)
	if err != nil {
		t.Fatal(err)
	}
	wsCfg, err := workspace.LoadConfig(ctx, git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	scope := workspace.NewWorkspaceRepoScope(wsDir, wsCfg)
	hctx := core.NewContext(wsDir, git, nil, scope, nil, core.DefaultGateConfig())
	if err := hctx.Register(NewFSObservationPlugin()); err != nil {
		t.Fatal(err)
	}

	implFile := filepath.Join(wsDir, "docs/features/demo/implementation.md")
	_ = os.MkdirAll(filepath.Dir(implFile), 0o755)
	ev := &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		State:     &core.FlowState{Repos: reposState, ReadonlyHeads: roHeads},
	}

	// Missing section fails in workspace mode.
	_ = os.WriteFile(implFile, []byte("# Impl\n"), 0o644)
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err == nil || !strings.Contains(err.Error(), "fs-observation") {
		t.Fatalf("expected fs-observation missing section error, got %v", err)
	}

	// Only covering api fails because web is also affected.
	_ = os.WriteFile(implFile, []byte("## Проверенные файлы и контракты\n- `api:internal/handler.go` — контракт API\n"), 0o644)
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err == nil || !strings.Contains(err.Error(), "web") {
		t.Fatalf("expected uncovered repo web error, got %v", err)
	}

	// Covering both api and web with real files AND secondary inline code backticks passes!
	_ = os.WriteFile(implFile, []byte("## Проверенные файлы и контракты\n- `api:internal/handler.go` — проверено поле `user.id` и тип `OrderStatus`\n- `repos/web/src/App.tsx` — UI компонент `CheckoutForm`\n"), 0o644)
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err != nil {
		t.Fatalf("expected fs-observation with inline code backticks to pass, got %v", err)
	}

	// External absolute paths, directories, and traversal must be rejected.
	for _, bad := range []string{"/etc/hosts", ".", "api:../../etc/hosts"} {
		_ = os.WriteFile(implFile, []byte("## Проверенные файлы и контракты\n- `"+bad+"` — bad\n"), 0o644)
		if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err == nil {
			t.Fatalf("expected fs-observation to reject %q", bad)
		}
	}
}

func TestTelemetryPluginAppendsJSONL(t *testing.T) {
	dir, _ := initRepo(t, t.TempDir(), map[string]string{"a.txt": "1\n"})
	git := core.NewExecGitRunner()
	hctx := core.NewContext(dir, git, nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	hctx.Now = func() time.Time { return time.Unix(1700000000, 0) }
	if err := hctx.Register(NewTelemetryPlugin()); err != nil {
		t.Fatal(err)
	}

	err := hctx.Hooks.EmitAfterTransition(context.Background(), hctx, &core.TransitionEvent{
		Slug:      "demo",
		NextStage: "accepted",
		State:     &core.FlowState{Fixes: 1, Fallbacks: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	commonDir, _ := core.GitCommonDir(context.Background(), git, dir)
	data, err := os.ReadFile(filepath.Join(commonDir, "yah-metrics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &row); err != nil {
		t.Fatal(err)
	}
	if row["slug"] != "demo" || row["event"] != "accepted" || row["fixes"] != float64(1) || row["fallbacks"] != float64(2) {
		t.Fatalf("unexpected telemetry row: %v", row)
	}
	if _, hasDur := row["duration_sec"]; hasDur {
		t.Fatalf("expected duration_sec to be omitted when StartedAt == 0, got %v", row["duration_sec"])
	}
	if _, hasVer := row["yah_version"]; hasVer {
		t.Fatalf("expected yah_version to be omitted when empty, got %v", row["yah_version"])
	}
	if row["target_branch"] != "main" {
		t.Fatalf("expected target_branch=main from default branch fallback, got %v", row["target_branch"])
	}

	// Verify duration_sec, yah_version, and explicit target_branch are recorded.
	hctx.Version = "v0.4.0"
	if err := hctx.Hooks.EmitAfterTransition(context.Background(), hctx, &core.TransitionEvent{
		Slug:      "demo2",
		NextStage: "accepted",
		State:     &core.FlowState{StartedAt: 1699999700, TargetBranch: "release/v0.4.0", Fixes: 0, Fallbacks: 0},
	}); err != nil {
		t.Fatal(err)
	}
	data2, err := os.ReadFile(filepath.Join(commonDir, "yah-metrics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data2)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines in metrics file, got %d", len(lines))
	}
	var row2 map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &row2); err != nil {
		t.Fatal(err)
	}
	if row2["duration_sec"] != float64(300) {
		t.Fatalf("expected duration_sec=300, got %v", row2["duration_sec"])
	}
	if row2["yah_version"] != "v0.4.0" {
		t.Fatalf("expected yah_version=v0.4.0, got %v", row2["yah_version"])
	}
	if row2["target_branch"] != "release/v0.4.0" {
		t.Fatalf("expected target_branch=release/v0.4.0, got %v", row2["target_branch"])
	}
}
