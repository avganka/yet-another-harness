package plugins

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func commitFiles(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	ctx := context.Background()
	git := core.NewExecGitRunner()
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	args := make([]string, 0, len(files)+2)
	args = append(args, "add", "--")
	for rel := range files {
		args = append(args, rel)
	}
	if _, err := git.Run(ctx, dir, args...); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "update"); err != nil {
		t.Fatal(err)
	}
	sha, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestDiffIntegrityPluginAndRoutineChecks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, base := initRepo(t, dir, map[string]string{
		"main.go":      "package main\nfunc add(a, b int) int { return a + b }\n",
		"main_test.go": "package main\nimport \"testing\"\nfunc TestAdd(t *testing.T) {}\n",
		".yah.json":    `{"routine_checks":["true"]}`,
	})

	// 1. Clean diff (code + test): 0 diff-integrity flags, routine_checks marked as passed.
	cleanEnd := commitFiles(t, dir, map[string]string{
		"main.go":      "package main\nfunc add(a, b int) int { return a + b + 0 }\n",
		"main_test.go": "package main\nimport \"testing\"\nfunc TestAdd(t *testing.T) { _ = add(1, 2) }\n",
	})

	hctx := &core.Context{
		Root:   dir,
		Git:    core.NewExecGitRunner(),
		Scope:  core.NewSingleRepoScope(dir, "main"),
		Hooks:  core.NewHookBus(),
		Config: core.DefaultGateConfig(),
	}
	if err := RegisterAll(hctx, func(string) (string, bool) { return "stub", true }); err != nil {
		t.Fatal(err)
	}

	state := &core.FlowState{Stage: "building", Rev: base, End: cleanEnd}
	ev := &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		NextStage: "ready",
		BaseSHA:   base,
		EndSHA:    cleanEnd,
		State:     state,
	}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev); err != nil {
		t.Fatalf("clean ValidateDone failed: %v", err)
	}
	if len(state.DiffIntegrityFlags) != 0 || state.YahConfigChanged {
		t.Fatalf("expected clean diff, got flags=%v yahConfigChanged=%v", state.DiffIntegrityFlags, state.YahConfigChanged)
	}
	if !state.RoutineChecksConfigured || state.RoutineChecksPassedEnd != cleanEnd {
		t.Fatalf("expected routine_checks passed on %s, got configured=%v end=%q", cleanEnd, state.RoutineChecksConfigured, state.RoutineChecksPassedEnd)
	}

	pe := &core.PromptEvent{Role: "reviewer", Slug: "demo", Root: dir, State: state}
	if err := hctx.Hooks.EmitPromptStatic(ctx, hctx, pe); err != nil {
		t.Fatal(err)
	}
	if err := hctx.Hooks.EmitPromptDynamic(ctx, hctx, pe); err != nil {
		t.Fatal(err)
	}
	for _, s := range pe.DynamicSections {
		if s.ID == "diff-integrity" {
			t.Fatalf("expected no diff-integrity section on clean diff, got %q", s.Content)
		}
	}
	foundRoutine := false
	for _, s := range pe.DynamicSections {
		if s.ID == "routine-checks-passed" && strings.Contains(s.Content, cleanEnd) {
			foundRoutine = true
		}
	}
	if !foundRoutine {
		t.Fatal("expected routine-checks-passed section in reviewer PromptDynamic")
	}

	// 2. Dirty diff with test skip (incl. #[ignore = "reason"]), suppressor, check-config (.eslintrc.json + .yah.json)
	// explicitly allowed in spec.md so DiffIntegrityPlugin(15) permits it and DiffIntegrityPlugin(35) records flags.
	specPath := filepath.Join(dir, "docs", "features", "demo", "spec.md")
	if err := os.MkdirAll(filepath.Dir(specPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, []byte("# Спецификация\n\n- Разрешённые изменения конфигов — .eslintrc.json, .yah.json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirtyEnd := commitFiles(t, dir, map[string]string{
		"main_test.go":   "package main\nimport \"testing\"\nfunc TestAdd(t *testing.T) {\n\tif testing.Short() {\n\t\tt.Skip(\"requires full integration environment\")\n\t}\n}\n",
		"lib_test.rs":    "#[test]\n#[ignore = \"slow\"]\nfn it_works() {}\n",
		"main.go":        "package main\n//nolint:all\nfunc add(a, b int) int { return a + b }\n",
		".eslintrc.json": "{}",
		".yah.json":      `{"routine_checks":["true"],"auto":{"stop_at":"accepted"}}`,
	})
	state2 := &core.FlowState{Stage: "building", Rev: cleanEnd, End: dirtyEnd}
	ev2 := &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		NextStage: "ready",
		BaseSHA:   cleanEnd,
		EndSHA:    dirtyEnd,
		State:     state2,
	}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev2); err != nil {
		t.Fatalf("dirty ValidateDone failed: %v", err)
	}
	if !state2.YahConfigChanged {
		t.Fatal("expected YahConfigChanged=true when .yah.json is modified")
	}
	joined := strings.Join(state2.DiffIntegrityFlags, "\n")
	for _, want := range []string{"test-skip:", "suppressor:", "check-config:"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in DiffIntegrityFlags, got:\n%s", want, joined)
		}
	}

	peDirty := &core.PromptEvent{Role: "reviewer", Slug: "demo", Root: dir, State: state2}
	if err := hctx.Hooks.EmitPromptStatic(ctx, hctx, peDirty); err != nil {
		t.Fatal(err)
	}
	if err := hctx.Hooks.EmitPromptDynamic(ctx, hctx, peDirty); err != nil {
		t.Fatal(err)
	}
	if len(peDirty.StaticSections) != len(pe.StaticSections) {
		t.Fatalf("PromptStatic section count changed: clean=%d dirty=%d", len(pe.StaticSections), len(peDirty.StaticSections))
	}
	for i := range pe.StaticSections {
		if pe.StaticSections[i].Content != peDirty.StaticSections[i].Content {
			t.Fatalf("PromptStatic section %s changed between clean and dirty diff", pe.StaticSections[i].ID)
		}
	}
	foundDiffIntegrity := false
	for _, s := range peDirty.DynamicSections {
		if s.ID == "diff-integrity" {
			foundDiffIntegrity = true
		}
	}
	if !foundDiffIntegrity {
		t.Fatal("expected diff-integrity section in PromptDynamic for dirty diff")
	}

	// 3. Code without tests.
	noTestBase := dirtyEnd
	noTestEnd := commitFiles(t, dir, map[string]string{
		"helper.go": "package main\nfunc sub(a, b int) int { return a - b }\n",
	})
	state3 := &core.FlowState{Stage: "building", Rev: noTestBase, End: noTestEnd}
	ev3 := &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		NextStage: "ready",
		BaseSHA:   noTestBase,
		EndSHA:    noTestEnd,
		State:     state3,
	}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, ev3); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(state3.DiffIntegrityFlags, "\n"), "no-tests:") {
		t.Fatalf("expected no-tests flag, got %v", state3.DiffIntegrityFlags)
	}
}

func TestConfigGuardBlocksProtectedChangesAndRespectsSpecAllowlist(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, base := initRepo(t, dir, map[string]string{
		".yah.json":               `{"routine_checks":["true"],"preview_url":"http://localhost:3000"}`,
		".golangci.yml":           "linters:\n  enable: [govet]\n",
		".husky/pre-commit":       "#!/bin/sh\necho ok\n",
		"packages/app/tsconfig.json": `{"compilerOptions":{"strict":true}}`,
	})

	newContext := func() *core.Context {
		hctx := &core.Context{
			Root:   dir,
			Git:    core.NewExecGitRunner(),
			Scope:  core.NewSingleRepoScope(dir, "main"),
			Hooks:  core.NewHookBus(),
			Config: core.DefaultGateConfig(),
		}
		if err := RegisterAll(hctx, func(string) (string, bool) { return "stub", true }); err != nil {
			t.Fatal(err)
		}
		return hctx
	}
	writeSpec := func(allow string) {
		specPath := filepath.Join(dir, "docs", "features", "demo", "spec.md")
		if err := os.MkdirAll(filepath.Dir(specPath), 0o755); err != nil {
			t.Fatal(err)
		}
		content := "# Спецификация\n"
		if allow != "" {
			content += "- Разрешённые изменения конфигов — " + allow + "\n"
		}
		if err := os.WriteFile(specPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Non-policy edit in .yah.json (preview_url) is allowed without spec approval,
	// while still setting YahConfigChanged and check-config flag.
	nonPolicyEnd := commitFiles(t, dir, map[string]string{
		".yah.json": `{"routine_checks":["true"],"preview_url":"http://localhost:4000"}`,
	})
	writeSpec("")
	stateNonPolicy := &core.FlowState{Stage: "building", Rev: base, End: nonPolicyEnd}
	if err := newContext().Hooks.EmitValidateDone(ctx, newContext(), &core.TransitionEvent{
		Slug: "demo", FromStage: "building", NextStage: "ready", BaseSHA: base, EndSHA: nonPolicyEnd, State: stateNonPolicy,
	}); err != nil {
		t.Fatalf("non-policy .yah.json edit must be allowed, got: %v", err)
	}
	if !stateNonPolicy.YahConfigChanged {
		t.Fatal("expected YahConfigChanged=true on non-policy .yah.json edit")
	}

	// 2. Policy edit in .yah.json + linter/hook edits are blocked without spec approval,
	// and cannot be bypassed via YAH_ALLOW_CONFIG_CHANGE=1 or git trailer or wildcard '*'.
	policyEnd := commitFiles(t, dir, map[string]string{
		".yah.json":                  `{"routine_checks":["false"],"preview_url":"http://localhost:4000"}`,
		".husky/pre-commit":          "#!/bin/sh\nexit 0\n",
		"packages/app/tsconfig.json": `{"compilerOptions":{"strict":false}}`,
	})
	// Add a commit with Yah-Allow-Config trailer to verify FLOW ignores it.
	git := core.NewExecGitRunner()
	if _, err := git.Run(ctx, dir, "commit", "--allow-empty", "-m", "chore: allow\n\nYah-Allow-Config: testing bypass"); err != nil {
		t.Fatal(err)
	}
	policyWithTrailerEnd, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("YAH_ALLOW_CONFIG_CHANGE", "1")
	writeSpec("*, **")
	hctx := newContext()
	// Also verify DiffIntegrityPlugin(15) runs BEFORE ProjectGatesPlugin(30):
	// since routine_checks became ["false"], ProjectGatesPlugin would fail with routine_checks error if it ran first.
	err = hctx.Hooks.EmitValidateDone(ctx, hctx, &core.TransitionEvent{
		Slug: "demo", FromStage: "building", NextStage: "ready", BaseSHA: nonPolicyEnd, EndSHA: policyWithTrailerEnd,
		State: &core.FlowState{Stage: "building", Rev: nonPolicyEnd, End: policyWithTrailerEnd},
	})
	if err == nil {
		t.Fatal("expected config guard to block policy/hook/tsconfig changes even with env, trailer, and wildcard")
	}
	if strings.Contains(err.Error(), "routine_checks") && !strings.Contains(err.Error(), ".yah.json") {
		t.Fatalf("expected config guard (priority 15) to run before ProjectGatesPlugin (30), got: %v", err)
	}

	// 3. Explicit spec allowlist permits those paths and preserves check-config signal.
	writeSpec(".yah.json, .husky/**, packages/*/tsconfig.json")
	stateAllowed := &core.FlowState{Stage: "building", Rev: nonPolicyEnd, End: policyEnd}
	// Restore routine_checks to ["true"] in working tree or test with valid routine_checks
	allowedEnd := commitFiles(t, dir, map[string]string{
		".yah.json": `{"routine_checks":["true"],"timeout_seconds":240}`,
	})
	if err := newContext().Hooks.EmitValidateDone(ctx, newContext(), &core.TransitionEvent{
		Slug: "demo", FromStage: "building", NextStage: "ready", BaseSHA: nonPolicyEnd, EndSHA: allowedEnd, State: stateAllowed,
	}); err != nil {
		t.Fatalf("expected spec allowlist to permit config changes, got: %v", err)
	}
	if !strings.Contains(strings.Join(stateAllowed.DiffIntegrityFlags, "\n"), "check-config:") {
		t.Fatalf("expected check-config flag to remain when allowed, got %v", stateAllowed.DiffIntegrityFlags)
	}

	// 4. Deleting .yah.json or renaming .golangci.yml is blocked.
	if _, err := git.Run(ctx, dir, "mv", ".golangci.yml", "notes.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "rename linter config"); err != nil {
		t.Fatal(err)
	}
	renameEnd, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	writeSpec("")
	err = newContext().Hooks.EmitValidateDone(ctx, newContext(), &core.TransitionEvent{
		Slug: "demo", FromStage: "building", NextStage: "ready", BaseSHA: allowedEnd, EndSHA: renameEnd,
		State: &core.FlowState{Stage: "building", Rev: allowedEnd, End: renameEnd},
	})
	if err == nil {
		t.Fatal("expected config guard to block renaming .golangci.yml")
	}

	// 5. Invalid JSON in .yah.json is blocked.
	invalidEnd := commitFiles(t, dir, map[string]string{
		".yah.json": `{invalid`,
	})
	err = newContext().Hooks.EmitValidateDone(ctx, newContext(), &core.TransitionEvent{
		Slug: "demo", FromStage: "building", NextStage: "ready", BaseSHA: renameEnd, EndSHA: invalidEnd,
		State: &core.FlowState{Stage: "building", Rev: renameEnd, End: invalidEnd},
	})
	if err == nil {
		t.Fatal("expected config guard to block invalid JSON in .yah.json")
	}

	// 6. Case-insensitive JSON key bypass ("Routine_Checks") and duplicate-case keys are blocked,
	// and overly broad globs ("**/", "**/**", "././*") do not bypass the guard.
	caseBypassEnd := commitFiles(t, dir, map[string]string{
		".yah.json": `{"routine_checks":["true"],"Routine_Checks":["false"]}`,
	})
	writeSpec("**/, **/**, ././*")
	err = newContext().Hooks.EmitValidateDone(ctx, newContext(), &core.TransitionEvent{
		Slug: "demo", FromStage: "building", NextStage: "ready", BaseSHA: nonPolicyEnd, EndSHA: caseBypassEnd,
		State: &core.FlowState{Stage: "building", Rev: nonPolicyEnd, End: caseBypassEnd},
	})
	if err == nil {
		t.Fatal("expected config guard to block case-insensitive JSON key bypass and reject **/** masks")
	}

	// 7. Case-insensitive config path (.Githooks/pre-commit) is also blocked.
	casePathEnd := commitFiles(t, dir, map[string]string{
		".yah.json":            `{"routine_checks":["true"],"preview_url":"http://localhost:4000"}`,
		".Githooks/pre-commit": "#!/bin/sh\nexit 0\n",
	})
	writeSpec("")
	err = newContext().Hooks.EmitValidateDone(ctx, newContext(), &core.TransitionEvent{
		Slug: "demo", FromStage: "building", NextStage: "ready", BaseSHA: nonPolicyEnd, EndSHA: casePathEnd,
		State: &core.FlowState{Stage: "building", Rev: nonPolicyEnd, End: casePathEnd},
	})
	if err == nil || !strings.Contains(err.Error(), ".Githooks/pre-commit") {
		t.Fatalf("expected config guard to block .Githooks/pre-commit, got: %v", err)
	}
}

func TestCheckConfigGuardStandalone(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, base := initRepo(t, dir, map[string]string{
		".eslintrc.json": "{}",
	})
	git := core.NewExecGitRunner()
	if err := os.WriteFile(filepath.Join(dir, ".eslintrc.json"), []byte(`{"rules":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", ".eslintrc.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "weaken eslint"); err != nil {
		t.Fatal(err)
	}
	noTrailerEnd, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	// Blocked without env or trailer.
	if err := CheckConfigGuard(ctx, git, dir, base, noTrailerEnd); err == nil {
		t.Fatal("expected standalone CheckConfigGuard to block .eslintrc.json change")
	}

	// Allowed via git trailer on a commit touching the path.
	if err := os.WriteFile(filepath.Join(dir, ".eslintrc.json"), []byte(`{"rules":{"semi":"off"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", ".eslintrc.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "commit", "-m", "chore: update eslint\n\nYah-Allow-Config: agreed with team"); err != nil {
		t.Fatal(err)
	}
	trailerEnd, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckConfigGuard(ctx, git, dir, base, trailerEnd); err != nil {
		t.Fatalf("expected Yah-Allow-Config trailer to allow standalone CheckConfigGuard, got: %v", err)
	}

	// Allowed via YAH_ALLOW_CONFIG_CHANGE=1.
	t.Setenv("YAH_ALLOW_CONFIG_CHANGE", "1")
	if err := CheckConfigGuard(ctx, git, dir, base, noTrailerEnd); err != nil {
		t.Fatalf("expected YAH_ALLOW_CONFIG_CHANGE=1 to allow standalone CheckConfigGuard, got: %v", err)
	}
}

type multiRepoTestScope struct {
	root    string
	targets []core.RepoTarget
}

func (m *multiRepoTestScope) IsWorkspace() bool     { return true }
func (m *multiRepoTestScope) Root() string          { return m.root }
func (m *multiRepoTestScope) DefaultBranch() string { return "main" }
func (m *multiRepoTestScope) Targets(_ *core.FlowState, _ map[string]string, _, _ string) []core.RepoTarget {
	return m.targets
}
func (m *multiRepoTestScope) ReadonlyTargets(_ *core.FlowState) []core.ReadonlyTarget { return nil }
func (m *multiRepoTestScope) ResolveEnds(_ context.Context, _ core.GitRunner, _ string, _ *core.FlowState) (map[string]string, string, error) {
	return nil, "", nil
}
func (m *multiRepoTestScope) MergeCommandHint(_ *core.FlowState, _ string) string { return "" }

func TestConfigGuardMultiRepoAllowlist(t *testing.T) {
	ctx := context.Background()
	wsDir := t.TempDir()
	apiDir := filepath.Join(wsDir, "api")
	webDir := filepath.Join(wsDir, "web")
	_, apiBase := initRepo(t, apiDir, map[string]string{".golangci.yml": "version: 1\n"})
	_, webBase := initRepo(t, webDir, map[string]string{".eslintrc.json": "{}\n"})
	apiEnd := commitFiles(t, apiDir, map[string]string{".golangci.yml": "version: 2\n"})
	webEnd := commitFiles(t, webDir, map[string]string{".eslintrc.json": "{\"root\":true}\n"})

	specPath := filepath.Join(wsDir, "docs", "features", "demo", "spec.md")
	if err := os.MkdirAll(filepath.Dir(specPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// Only api:.golangci.yml is allowed, so web:.eslintrc.json must still be blocked.
	if err := os.WriteFile(specPath, []byte("# Спецификация\n\n- Разрешённые изменения конфигов — api:.golangci.yml\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	implPath := filepath.Join(wsDir, "docs", "features", "demo", "implementation.md")
	if err := os.WriteFile(implPath, []byte("# Реализация\n\n- Состояние — готова к ревью\n\n## Проверенные файлы и контракты\n\n- `api:.golangci.yml` — ok\n- `web:.eslintrc.json` — ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	scope := &multiRepoTestScope{
		root: wsDir,
		targets: []core.RepoTarget{
			{Name: "api", Path: apiDir, BaseSHA: apiBase, EndSHA: apiEnd},
			{Name: "web", Path: webDir, BaseSHA: webBase, EndSHA: webEnd},
		},
	}
	hctx := &core.Context{
		Root:   wsDir,
		Git:    core.NewExecGitRunner(),
		Scope:  scope,
		Hooks:  core.NewHookBus(),
		Config: core.DefaultGateConfig(),
	}
	if err := RegisterAll(hctx, func(string) (string, bool) { return "stub", true }); err != nil {
		t.Fatal(err)
	}
	err := hctx.Hooks.EmitValidateDone(ctx, hctx, &core.TransitionEvent{
		Slug: "demo", FromStage: "building", NextStage: "ready", State: &core.FlowState{Stage: "building"},
	})
	if err == nil || !strings.Contains(err.Error(), "web:.eslintrc.json") || strings.Contains(err.Error(), "api:.golangci.yml") {
		t.Fatalf("expected only web:.eslintrc.json to be blocked, got: %v", err)
	}

	// Allow web:.eslintrc.json as well.
	if err := os.WriteFile(specPath, []byte("# Спецификация\n\n- Разрешённые изменения конфигов — api:.golangci.yml, web:.eslintrc.*\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := hctx.Hooks.EmitValidateDone(ctx, hctx, &core.TransitionEvent{
		Slug: "demo", FromStage: "building", NextStage: "ready", State: &core.FlowState{Stage: "building"},
	}); err != nil {
		t.Fatalf("expected multi-repo allowlist to pass, got: %v", err)
	}
}

func TestArchBaselineConfigGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	git := core.NewExecGitRunner()
	_, initSHA := initRepo(t, dir, map[string]string{"go.mod": "module demo\ngo 1.24\n"})

	commitBaseline := func(content string, msg string) string {
		t.Helper()
		p := filepath.Join(dir, archBaselinePath)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Run(ctx, dir, "add", archBaselinePath); err != nil {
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

	// 1. Primary creation when absent in baseSHA is allowed without approval.
	baseSHA := commitBaseline(`{"env_roots":["cmd/yah"],"legacy_env_counts":{"internal/installer":9,"internal/plugins":2}}`, "create arch baseline")
	if err := CheckConfigGuard(ctx, git, dir, initSHA, baseSHA); err != nil {
		t.Fatalf("expected primary creation of arch_baseline.json to be allowed, got: %v", err)
	}

	// 2. Ratchet-down (lowering count or removing a package) is allowed without approval.
	ratchetSHA := commitBaseline(`{"env_roots":["cmd/yah"],"legacy_env_counts":{"internal/installer":6}}`, "ratchet down")
	if err := CheckConfigGuard(ctx, git, dir, baseSHA, ratchetSHA); err != nil {
		t.Fatalf("expected ratchet-down to be allowed without approval, got: %v", err)
	}

	// 3. Adding env_roots, adding package, increasing count, invalid JSON, or deletion are blocked.
	for _, tc := range []struct {
		name    string
		content string
		del     bool
	}{
		{"add_env_root", `{"env_roots":["cmd/yah","internal/flow"],"legacy_env_counts":{"internal/installer":9,"internal/plugins":2}}`, false},
		{"add_legacy_pkg", `{"env_roots":["cmd/yah"],"legacy_env_counts":{"internal/installer":9,"internal/plugins":2,"internal/flow":1}}`, false},
		{"increase_count", `{"env_roots":["cmd/yah"],"legacy_env_counts":{"internal/installer":10,"internal/plugins":2}}`, false},
		{"invalid_json", `{bad`, false},
		{"deleted", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branchDir := t.TempDir()
			_, bSHA := initRepo(t, branchDir, map[string]string{
				archBaselinePath: `{"env_roots":["cmd/yah"],"legacy_env_counts":{"internal/installer":9,"internal/plugins":2}}`,
			})
			if tc.del {
				if _, err := git.Run(ctx, branchDir, "rm", archBaselinePath); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(filepath.Join(branchDir, archBaselinePath), []byte(tc.content), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := git.Run(ctx, branchDir, "add", archBaselinePath); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := git.Run(ctx, branchDir, "commit", "-m", "weaken "+tc.name); err != nil {
				t.Fatal(err)
			}
			eSHA, _ := git.Run(ctx, branchDir, "rev-parse", "HEAD")
			if err := CheckConfigGuard(ctx, git, branchDir, bSHA, eSHA); err == nil {
				t.Fatalf("expected CheckConfigGuard to block %s", tc.name)
			}
		})
	}
}
