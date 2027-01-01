package installer

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"yah/internal/core"
)

func migrationFile(t *testing.T, root, rel, content string) {
	t.Helper()
	if err := core.WriteFileAtomic(filepath.Join(root, rel), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func report(t *testing.T, opts MigrationOptions) migrationReport {
	t.Helper()
	var b bytes.Buffer
	if err := Migrate(opts, &b); err != nil {
		t.Fatal(err)
	}
	var r migrationReport
	if err := json.Unmarshal(b.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "PRIVATE") {
		t.Fatal("command or secret in report")
	}
	return r
}

func TestMigrationUpgrade(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, data string) { migrationFile(t, dir, rel, data) }
	write(".orca-gates.json", `{"routine_checks":["touch PRIVATE"],"preview_command":"serve {port}","preview_ready_timeout":5,"timeout_seconds":10,"hooks":{"validate_done":[{"command":"touch PRIVATE"}]}}`)
	write("docs/agent-workflow/gates.json", `{"timeout_seconds":900}`)
	write(".yah.json", `{"timeout_seconds":45,"custom":9007199254740993,"git":{"fetch_before_branch":false}}`)
	write("AGENTS.md", "house rules")
	write("docs/agent-workflow/roles.md", "old roles")
	write("docs/agent-workflow/flow.py", "legacy")
	write("docs/agent-workflow/gates.py", "custom")
	write("docs/agent-workflow/installed-files.txt", core.BytesDigest([]byte("old roles"))+" docs/agent-workflow/roles.md\n")
	opts := MigrationOptions{Target: dir}
	r := report(t, opts)
	if r.Applied || r.Fingerprint == "" || !slices.Equal(r.AddFields, []string{"preview_command", "preview_ready_timeout", "routine_checks"}) || !slices.Equal(r.KeepFields, []string{"timeout_seconds"}) || !slices.Equal(r.ManualFields, []string{"hooks"}) {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "docs/agent-workflow/flow.py")); err != nil {
		t.Fatal("analysis mutated source")
	}
	opts.Apply = r.Fingerprint
	if !report(t, opts).Applied {
		t.Fatal("apply failed")
	}
	cfg, err := core.LoadGateConfig(dir)
	if err != nil || cfg.TimeoutSeconds != 45 || cfg.EffectiveGit().FetchEnabled() || !slices.Equal(cfg.RoutineChecks, []string{"touch PRIVATE"}) || len(cfg.Hooks) > 0 {
		t.Fatalf("%+v %v", cfg, err)
	}
	for _, rel := range []string{"PRIVATE", "docs/agent-workflow/workspace-services-guide.md"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s", rel)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "docs/agent-workflow/roles.md")); err != nil || string(b) == "old roles" {
		t.Fatalf("expected managed roles.md to be updated, got %q (%v)", string(b), err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".agents/skills/migrate/SKILL.md")); err != nil || !strings.Contains(string(b), "name: migrate") {
		t.Fatalf("missing migrate skill: %v", err)
	}
	for rel, want := range map[string]string{"AGENTS.md": "house rules", "docs/agent-workflow/flow.py": "legacy", "docs/agent-workflow/gates.py": "custom", ".yah.json": "9007199254740993"} {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil || !strings.Contains(string(b), want) {
			t.Fatalf("%s: %v", rel, err)
		}
	}
	opts.Apply = ""
	again := report(t, opts)
	if len(again.AddFields) != 0 || len(again.Conflicts) != 0 {
		t.Fatalf("unexpected reapply %+v", again)
	}
	for _, a := range again.Templates {
		if a.modifies() {
			t.Fatal(a)
		}
	}
}

func TestMigrateExternalProject(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	migrationFile(t, src, ".claude/settings.json", `{"hooks":{"PreToolUse":"PRIVATE"}}`)
	migrationFile(t, src, ".cursor/rules/api.mdc", "PRIVATE")
	migrationFile(t, src, ".harness/.env", "PRIVATE")
	migrationFile(t, src, ".github/workflows/check.yml", "PRIVATE")
	migrationFile(t, src, "docs/agent-workflow/gates.json", `{"preview_url":"http://localhost:{port}","timeout_seconds":-1,"routine_checks":["lint"]}`)
	migrationFile(t, dst, "docs/agent-workflow/config.json", `{"routine_checks":[]}`)
	opts := MigrationOptions{Target: dst, From: src, ConfigOnly: true}
	r := report(t, opts)
	if len(r.Templates) != 0 || !slices.Equal(r.AddFields, []string{"preview_url"}) || !slices.Equal(r.ManualFields, []string{"timeout_seconds"}) {
		t.Fatalf("%+v", r)
	}
	opts.Prompt = true
	var b bytes.Buffer
	if err := Migrate(opts, &b); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{".claude/settings.json", ".cursor/rules/api.mdc", ".github/workflows/check.yml", "validate_done", "prompt_dynamic", r.Fingerprint} {
		if !strings.Contains(b.String(), token) {
			t.Fatal(token)
		}
	}
	if strings.Contains(b.String(), "PRIVATE") || strings.Contains(b.String(), ".harness/.env") {
		t.Fatal("sensitive content")
	}
	opts.Prompt = false
	opts.Apply = r.Fingerprint
	report(t, opts)
	for _, p := range []string{filepath.Join(dst, ".agents"), filepath.Join(dst, ".yah.json"), filepath.Join(src, ".yah.json")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s", p)
		}
	}
	cfg, err := core.LoadGateConfig(dst)
	if err != nil || !cfg.HasRoutineChecks || len(cfg.RoutineChecks) != 0 {
		t.Fatal(cfg, err)
	}
	data, err := os.ReadFile(filepath.Join(dst, r.ConfigTarget))
	if err != nil || !bytes.Contains(data, []byte("localhost")) {
		t.Fatal(err)
	}
}

func TestMigrationPreflight(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationOptions{Target: dir}
	migrationFile(t, dir, ".orca-gates.json", `{"routine_checks":["first"]}`)
	opts.Apply = report(t, opts).Fingerprint
	migrationFile(t, dir, ".orca-gates.json", `{"routine_checks":["other"]}`)
	if err := Migrate(opts, io.Discard); err == nil {
		t.Fatal("accepted stale plan")
	}
	opts.Apply = ""
	for _, rel := range []string{"docs/agent-workflow/roles.md", ".agents/skills/builder/SKILL.md"} {
		migrationFile(t, dir, rel, "custom")
	}
	r := report(t, opts)
	if len(r.Conflicts) != 2 || r.Fingerprint != "" {
		t.Fatal(r)
	}
	opts.Apply = "force"
	if err := Migrate(opts, io.Discard); err == nil {
		t.Fatal("accepted conflict")
	}
	for _, p := range []string{"AGENTS.md", ".yah.json"} {
		if _, err := os.Stat(filepath.Join(dir, p)); !os.IsNotExist(err) {
			t.Fatal("partial migration")
		}
	}
}

func TestMigrationRejectsUnsafeConfig(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, ".orca-gates.json", "[1]")
	if err := Migrate(MigrationOptions{Target: dir}, io.Discard); err == nil {
		t.Fatal("accepted invalid JSON object")
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "docs")); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(MigrationOptions{Target: dir, ConfigOnly: true}, io.Discard); err == nil || !strings.Contains(err.Error(), "пределы") {
		t.Fatalf("outside path: %v", err)
	}
}

func TestMigrateDiscoversCustomDocsADRAndMissingSetup(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, data string) { migrationFile(t, dir, rel, data) }
	write("AGENTS.md", "# Custom house rules\nKeep services decoupled.\n")
	write("docs/adr/0001-auth.md", "# Auth ADR\n")
	write("docs/diagram.png", "binary-png")
	write("decisions/0002-db.md", "# DB decision\n")
	write(".opencode/plugins/guard.ts", "export default {}")
	write("scripts/verify.sh", "#!/bin/sh\necho ok\n")
	write("package.json", `{"dependencies":{"react":"^19.0.0"}}`)
	if err := os.MkdirAll(filepath.Join(dir, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}

	r := report(t, MigrationOptions{Target: dir})
	if !slices.Contains(r.Review["docs"], "docs/adr/0001-auth.md") || !slices.Contains(r.Review["docs"], "decisions/0002-db.md") {
		t.Fatalf("expected custom docs/ADR in review[docs], got %v", r.Review["docs"])
	}
	if slices.Contains(r.Review["docs"], "docs/diagram.png") {
		t.Fatalf("binary media should be skipped from review[docs]: %v", r.Review["docs"])
	}
	if !slices.Contains(r.Review["agents"], ".opencode/plugins/guard.ts") {
		t.Fatalf("expected opencode plugin in review[agents], got %v", r.Review["agents"])
	}
	if !slices.Contains(r.Review["checks"], "scripts/verify.sh") {
		t.Fatalf("expected scripts/verify.sh in review[checks], got %v", r.Review["checks"])
	}
	for _, want := range []string{"ARCHITECTURE.md", "DESIGN.md", "agents_entrypoint", "git_hooks", "git_policy", "routine_checks", "runtime"} {
		if !slices.Contains(r.Missing, want) {
			t.Fatalf("missing %q in missing_setup: %v", want, r.Missing)
		}
	}
}

func TestMigrateWorkspaceFlagIncludesWorkspaceGuide(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, "AGENTS.md", "# Custom multi-repo harness\n")
	if err := Migrate(MigrationOptions{Target: dir, Workspace: true, ConfigOnly: true}, io.Discard); err == nil {
		t.Fatal("expected error for --workspace + --config-only")
	}
	r := report(t, MigrationOptions{Target: dir, Workspace: true})
	if !r.Workspace {
		t.Fatalf("expected workspace=true, got %+v", r)
	}
	hasGuide := false
	for _, a := range r.Templates {
		if a.Path == "docs/agent-workflow/workspace-services-guide.md" {
			hasGuide = true
			break
		}
	}
	if !hasGuide {
		t.Fatalf("expected workspace-services-guide.md in templates for --workspace: %+v", r.Templates)
	}
	if !slices.Contains(r.Missing, "workspace.json") {
		t.Fatalf("expected workspace.json in missing_setup: %v", r.Missing)
	}
	if slices.Contains(r.Missing, "routine_checks") {
		t.Fatalf("workspace root should not require routine_checks: %v", r.Missing)
	}
}

func TestMigrateDetectsNestedGitReposWithoutWorkspaceFlag(t *testing.T) {
	dir := t.TempDir()
	// Depth-1 git repo + depth-2 git repo (file-based .git as in worktrees/submodules),
	// plus a regular monorepo subdir without .git and a node_modules repo that must be ignored.
	for _, gitDir := range []string{
		filepath.Join(dir, "api", ".git"),
		filepath.Join(dir, "node_modules", "ignored-pkg", ".git"),
	} {
		if err := os.MkdirAll(gitDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	migrationFile(t, dir, "services/web/.git", "gitdir: ../../.git/modules/web\n")
	migrationFile(t, dir, "packages/shared/index.ts", "export {}\n")

	r := report(t, MigrationOptions{Target: dir})
	if !slices.Equal(r.NestedRepos, []string{"api", "services/web"}) {
		t.Fatalf("expected nested_repos [api services/web], got %v", r.NestedRepos)
	}
	if !slices.Contains(r.Missing, "workspace.json") {
		t.Fatalf("expected workspace.json hint in missing_setup, got %v", r.Missing)
	}
	if slices.Contains(r.Missing, "routine_checks") {
		t.Fatalf("detected workspace container should not simultaneously require routine_checks: %v", r.Missing)
	}
}

func TestMigratePreservesShellOperatorsAndFileModeAndWorktreeHooks(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, ".orca-gates.json", `{"routine_checks":["npm run lint && npm test 2>&1"],"preview_url":"http://localhost:3000/?a=1&b=2"}`)
	// AGENTS.md with roles.md but missing role-orchestrator.md must still trigger agents_entrypoint.
	migrationFile(t, dir, "AGENTS.md", "See docs/agent-workflow/roles.md\n")
	// Simulated git worktree (.git file pointing to gitdir with commondir).
	commonGit := filepath.Join(t.TempDir(), "common-git")
	wtGit := filepath.Join(commonGit, "worktrees", "wt1")
	if err := os.MkdirAll(filepath.Join(commonGit, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wtGit, 0o755); err != nil {
		t.Fatal(err)
	}
	migrationFile(t, wtGit, "commondir", "../..\n")
	migrationFile(t, dir, ".git", "gitdir: "+wtGit+"\n")

	opts := MigrationOptions{Target: dir}
	r := report(t, opts)
	if !slices.Contains(r.Missing, "agents_entrypoint") {
		t.Fatalf("expected agents_entrypoint when role-orchestrator.md missing: %v", r.Missing)
	}
	if !slices.Contains(r.Missing, "git_hooks") {
		t.Fatalf("expected git_hooks missing in worktree checkout: %v", r.Missing)
	}

	opts.Apply = r.Fingerprint
	if !report(t, opts).Applied {
		t.Fatal("apply failed")
	}
	cfgPath := filepath.Join(dir, ".yah.json")
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("expected .yah.json mode 0644, got %o", info.Mode().Perm())
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`\u0026`)) || bytes.Contains(raw, []byte(`\u003e`)) {
		t.Fatalf("shell/URL operators were HTML-escaped: %s", raw)
	}
	if !bytes.Contains(raw, []byte(`npm run lint && npm test 2>&1`)) || !bytes.Contains(raw, []byte(`?a=1&b=2`)) {
		t.Fatalf("expected unescaped commands/URLs: %s", raw)
	}
}

func TestMigrateFromExternalSourceDetectsNestedRepos(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "repos", "api", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := report(t, MigrationOptions{Target: dst, From: src})
	if !slices.Equal(r.NestedRepos, []string{"repos/api"}) {
		t.Fatalf("expected nested_repos from --from source, got %v", r.NestedRepos)
	}
	if !slices.Contains(r.Missing, "workspace.json") {
		t.Fatalf("expected workspace.json hint from --from source, got %v", r.Missing)
	}
}

func TestMigrateAutoDetectsRichSingleRepoYahConfig(t *testing.T) {
	t.Setenv("YAH_RUNTIME", "")
	t.Setenv("ORCA_TERMINAL_HANDLE", "term-1")
	t.Setenv("ORCA_CLI_COMMAND", "")
	t.Setenv("OPENCODE", "")
	t.Setenv("CLAUDECODE", "")
	t.Setenv("CODEX_THREAD_ID", "")

	dir := t.TempDir()
	write := func(rel, data string) { migrationFile(t, dir, rel, data) }

	// Git metadata with embedded secret in remote URL (must NEVER leak into report!).
	write(".git/HEAD", "ref: refs/heads/main\n")
	write(".git/config", "[remote \"origin\"]\n\turl = https://PRIVATE:secret@github.com/acme/demo.git\n[pull]\n\trebase = true\n")
	write(".git/refs/remotes/origin/HEAD", "ref: refs/remotes/origin/main\n")
	write(".git/refs/heads/main", "1111111\n")
	write(".git/refs/heads/develop", "2222222\n")
	write(".git/refs/heads/release/v1", "3333333\n")
	write(".git/refs/heads/feature/APP-10-auth", "4444444\n")
	write(".git/refs/heads/feature/APP-11-billing", "5555555\n")
	write(".git/logs/HEAD", strings.Join([]string{
		"000 111 Dev <d@e.co> 1 +0000\tcommit (initial): feat(core): init project",
		"111 222 Dev <d@e.co> 2 +0000\tcommit: fix(api): handle PRIVATE edge case",
		"222 333 Dev <d@e.co> 3 +0000\tcommit: chore: update deps",
	}, "\n")+"\n")
	write(".git/hooks/pre-commit", "#!/usr/bin/env bash\n# orca-git-guardrail\n")

	// Frontend + Backend stack + connectors + hook candidates.
	write("pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
	write("vite.config.ts", "export default {}\n")
	write("package.json", `{"dependencies":{"react":"^19.0.0"},"scripts":{"typecheck":"tsc --noEmit PRIVATE","lint":"eslint .","test":"vitest","dev":"vite"}}`)
	write("go.mod", "module example.com/demo\n\nrequire github.com/gin-gonic/gin v1.10.0\n")
	write(".yah/connectors/github.json", `{"kind":"http","base_url":"https://api.github.com"}`)
	write(".husky/pre-commit", "#!/bin/sh\necho PRIVATE\n")
	write("api/openapi.yaml", "openapi: 3.1.0\n")
	write(".env.local", "SECRET=PRIVATE\n")

	opts := MigrationOptions{Target: dir}
	r := report(t, opts)
	if r.Detected == nil {
		t.Fatal("expected detected block")
	}
	if !slices.Equal(r.Detected.WorktreeIncludeHints, []string{".env.local"}) {
		t.Fatalf("expected worktree_include_hints [.env.local], got %v", r.Detected.WorktreeIncludeHints)
	}
	if len(r.AgentAnalyze) == 0 {
		t.Fatal("expected non-empty agent_analyze checklist")
	}
	if r.Detected.Runtime != "orca" {
		t.Fatalf("expected runtime orca, got %q", r.Detected.Runtime)
	}
	if !slices.Equal(r.Detected.Packs, []string{"backend", "frontend"}) {
		t.Fatalf("expected packs [backend frontend], got %v", r.Detected.Packs)
	}
	wantChecks := []string{"pnpm run typecheck", "pnpm run lint", "pnpm run test -- --run", "go vet ./..."}
	if !slices.Equal(r.Detected.RoutineChecks, wantChecks) {
		t.Fatalf("expected checks %v, got %v", wantChecks, r.Detected.RoutineChecks)
	}
	if r.Detected.PreviewCommand != "pnpm run dev --port {port} --host 127.0.0.1 --strictPort" || r.Detected.PreviewURL != "http://127.0.0.1:{port}" || r.Detected.PreviewTimeout != 30 {
		t.Fatalf("unexpected preview detection: %+v", r.Detected)
	}
	if !r.Detected.LegacyGitHooks {
		t.Fatal("expected legacy_git_hooks=true")
	}
	if len(r.Detected.HookCandidates) < 2 {
		t.Fatalf("expected hook candidates, got %+v", r.Detected.HookCandidates)
	}
	g := r.Detected.Git
	if g == nil || g.DefaultBranch != "main" || g.Remote != "origin" || g.FetchBeforeBranch == nil || !*g.FetchBeforeBranch ||
		!slices.Equal(g.ProtectedBranches, []string{"develop", "release/*"}) ||
		g.CommitPreset != "conventional" || g.TicketPattern != "[A-Z]+-[0-9]+" ||
		!g.RequireTicketInBranch || g.BranchTemplate != "feature/{ticket}-{slug}" ||
		g.SyncStrategy != "rebase" || g.PushPolicy != "deny" || g.FinishMode != "local-merge" ||
		g.PR == nil || g.PR.Provider != "github" || g.PR.Connector != "github" {
		t.Fatalf("unexpected git detection: %+v", g)
	}

	// Apply and verify rich .yah.json + idempotency.
	opts.Apply = r.Fingerprint
	if !report(t, opts).Applied {
		t.Fatal("apply failed")
	}
	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatalf("LoadGateConfig failed: %v", err)
	}
	if cfg.Runtime != "orca" || !slices.Equal(cfg.Packs, []string{"backend", "frontend"}) ||
		!slices.Equal(cfg.RoutineChecks, wantChecks) || cfg.TimeoutSeconds != 120 ||
		cfg.FreshBuilderOnFix != "auto" || cfg.FSObservation != "workspace" ||
		cfg.Git == nil || cfg.Git.CommitPreset != "conventional" || cfg.Git.PR == nil || cfg.Git.PR.Connector != "github" {
		t.Fatalf("loaded .yah.json mismatch: %+v", cfg)
	}

	opts.Apply = ""
	again := report(t, opts)
	if len(again.AutoFields) != 0 || len(again.AddFields) != 0 {
		t.Fatalf("expected idempotent re-plan, got add=%v auto=%v", again.AddFields, again.AutoFields)
	}
}

func TestMigrateEnrichesExistingMinimalYahConfigWithoutOverwriting(t *testing.T) {
	t.Setenv("YAH_RUNTIME", "")
	t.Setenv("ORCA_TERMINAL_HANDLE", "")
	t.Setenv("ORCA_CLI_COMMAND", "")

	dir := t.TempDir()
	write := func(rel, data string) { migrationFile(t, dir, rel, data) }
	write(".yah.json", "{\n  \"runtime\": \"orca\",\n  \"git\": {\n    \"default_branch\": \"main\",\n    \"push_policy\": \"deny\"\n  }\n}\n")
	write(".git/HEAD", "ref: refs/heads/main\n")
	write(".git/config", "[remote \"origin\"]\n\turl = git@github.com:acme/app.git\n")
	write(".git/refs/heads/main", "111\n")
	write(".git/refs/heads/develop", "222\n")
	write("commitlint.config.cjs", "module.exports = {}\n")
	write("go.mod", "module example.com/app\n\nrequire github.com/labstack/echo/v4 v4.12.0\n")

	opts := MigrationOptions{Target: dir}
	r := report(t, opts)
	if !slices.Contains(r.AutoFields, "packs") || !slices.Contains(r.AutoFields, "routine_checks") || !slices.Contains(r.AutoFields, "git.commit_preset") || !slices.Contains(r.AutoFields, "git.pr") {
		t.Fatalf("expected enrichment auto_fields, got %v", r.AutoFields)
	}
	if slices.Contains(r.AutoFields, "role_models") {
		t.Fatalf("must not auto-fill hardcoded role_models: %v", r.AutoFields)
	}
	if !slices.Contains(r.Missing, "role_models") {
		t.Fatalf("expected role_models in missing_setup for runtime=orca without role_models: %v", r.Missing)
	}
	if slices.Contains(r.AutoFields, "runtime") || slices.Contains(r.AutoFields, "git.default_branch") || slices.Contains(r.AutoFields, "git.push_policy") {
		t.Fatalf("must not overwrite existing fields: %v", r.AutoFields)
	}
	opts.Apply = r.Fingerprint
	if !report(t, opts).Applied {
		t.Fatal("apply failed")
	}
	cfg, err := core.LoadGateConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime != "orca" || cfg.Git == nil || cfg.Git.DefaultBranch != "main" || cfg.Git.PushPolicy != "deny" ||
		cfg.Git.CommitPreset != "conventional" || !slices.Equal(cfg.Git.ProtectedBranches, []string{"develop"}) ||
		cfg.Git.PR == nil || cfg.Git.PR.Provider != "github" || !slices.Equal(cfg.Packs, []string{"backend"}) {
		t.Fatalf("unexpected enriched config: %+v", cfg)
	}

	opts.Apply = ""
	again := report(t, opts)
	if len(again.AutoFields) != 0 {
		t.Fatalf("expected 0 auto_fields after apply, got %v", again.AutoFields)
	}
}

func TestMigrateMultiRepoWorkspaceUsesYahJsonDefaultBranchAndWarnsOnWorkspaceJsonDuplicate(t *testing.T) {
	t.Setenv("YAH_RUNTIME", "orca")

	parent := t.TempDir()
	wsDir := filepath.Join(parent, "agent-harness")
	apiDir := filepath.Join(parent, "movie-api")
	webDir := filepath.Join(parent, "movie-web")
	for _, d := range []string{wsDir, apiDir, webDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	migrationFile(t, wsDir, ".git/HEAD", "ref: refs/heads/main\n")
	migrationFile(t, wsDir, ".git/refs/heads/main", "111\n")
	migrationFile(t, wsDir, "workspace.json", `{
  "repos_dir": "repos",
  "repos": {
    "movie-api": {"path": "../movie-api", "default_branch": "main", "hooks_managed": true},
    "movie-web": {"path": "../movie-web", "default_branch": "main", "hooks_managed": true}
  }
}`)

	// movie-api: Go backend + GitHub remote + conventional commits + legacy .orca-gates.json & legacy hooks.
	migrationFile(t, apiDir, ".git/HEAD", "ref: refs/heads/main\n")
	migrationFile(t, apiDir, ".git/config", "[remote \"origin\"]\n\turl = https://github.com/acme/movie-api.git\n")
	migrationFile(t, apiDir, ".git/refs/heads/main", "111\n")
	migrationFile(t, apiDir, ".git/hooks/pre-commit", "#!/usr/bin/env bash\n# orca-git-guardrail\n")
	migrationFile(t, apiDir, "go.mod", "module acme/movie-api\n\nrequire github.com/gin-gonic/gin v1.10.0\n")
	migrationFile(t, apiDir, "commitlint.config.js", "module.exports = {}\n")
	migrationFile(t, apiDir, ".orca-gates.json", `{"routine_checks":["go test ./..."]}`)

	// movie-web: React/Vite frontend + GitHub remote + legacy .orca-gates.json.
	migrationFile(t, webDir, ".git/HEAD", "ref: refs/heads/main\n")
	migrationFile(t, webDir, ".git/config", "[remote \"origin\"]\n\turl = https://github.com/acme/movie-web.git\n")
	migrationFile(t, webDir, ".git/refs/heads/main", "111\n")
	migrationFile(t, webDir, "package.json", `{"dependencies":{"react":"^19.0.0"},"scripts":{"typecheck":"tsc --noEmit","dev":"vite"}}`)
	migrationFile(t, webDir, "vite.config.ts", "export default {}\n")
	migrationFile(t, webDir, ".orca-gates.json", `{"routine_checks":["npm run typecheck"]}`)

	opts := MigrationOptions{Target: wsDir}
	r := report(t, opts)
	if !r.Workspace || r.Detected == nil || r.Detected.Git == nil {
		t.Fatalf("expected workspace detection with git, got %+v", r)
	}
	if r.Detected.Git.DefaultBranch != "main" {
		t.Fatalf("workspace root .yah.json must populate git.default_branch=main, got %q", r.Detected.Git.DefaultBranch)
	}
	if r.Detected.Git.CommitPreset != "conventional" || r.Detected.Git.PR == nil || r.Detected.Git.PR.Provider != "github" {
		t.Fatalf("expected aggregated git conventions from services, got %+v", r.Detected.Git)
	}
	if len(r.Detected.Services) != 2 {
		t.Fatalf("expected 2 detected services, got %+v", r.Detected.Services)
	}
	if !r.Detected.Services[0].LegacyGitHooks || !slices.Equal(r.Detected.Services[0].LegacyConfigs, []string{".orca-gates.json"}) {
		t.Fatalf("expected legacy hooks & configs reported on movie-api: %+v", r.Detected.Services[0])
	}
	if r.Detected.Services[1].PreviewCommand == "" || !slices.Equal(r.Detected.Services[1].Packs, []string{"frontend"}) {
		t.Fatalf("expected frontend preview & pack on movie-web: %+v", r.Detected.Services[1])
	}
	// Redundant default_branch in workspace.json must produce a clear warning.
	foundWarn := false
	for _, w := range r.Warnings {
		if strings.Contains(w, "workspace.json") && strings.Contains(w, "git.default_branch") {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("expected warning about redundant default_branch in workspace.json, got %v", r.Warnings)
	}
	// AgentAnalyze must instruct the agent to enrich workspace.json metadata & services.
	foundWsTask := false
	for _, task := range r.AgentAnalyze {
		if strings.Contains(task, "workspace.json") && strings.Contains(task, "depends_on") {
			foundWsTask = true
		}
	}
	if !foundWsTask {
		t.Fatalf("expected workspace enrichment item in agent_analyze, got %v", r.AgentAnalyze)
	}

	opts.Apply = r.Fingerprint
	if !report(t, opts).Applied {
		t.Fatal("apply failed")
	}
	cfg, err := core.LoadGateConfig(wsDir)
	if err != nil || cfg.Git == nil || cfg.Git.DefaultBranch != "main" {
		t.Fatalf("expected root .yah.json to have git.default_branch=main: %+v %v", cfg, err)
	}

	// Service --config-only migration populates service-local fields + reports legacy_configs, never runtime/git.
	svcOpts := MigrationOptions{Target: webDir, ConfigOnly: true}
	svcRep := report(t, svcOpts)
	if !slices.Equal(svcRep.LegacyConfigs, []string{".orca-gates.json"}) {
		t.Fatalf("expected legacy_configs on service, got %v", svcRep.LegacyConfigs)
	}
	if slices.Contains(svcRep.AutoFields, "runtime") || slices.Contains(svcRep.AutoFields, "git") {
		t.Fatalf("config-only must not auto-add runtime/git: %v", svcRep.AutoFields)
	}
	if !slices.Contains(svcRep.AutoFields, "packs") || !slices.Contains(svcRep.AutoFields, "preview_command") {
		t.Fatalf("expected service-local packs and preview_command in auto_fields: %v", svcRep.AutoFields)
	}
	svcOpts.Apply = svcRep.Fingerprint
	if !report(t, svcOpts).Applied {
		t.Fatal("service apply failed")
	}
}

func TestMigrateCompatibleLegacyConfigMigratesFullGateConfigFields(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, ".orca-flow.json", `{
  "packs": ["backend", "frontend"],
  "runtime": "orca",
  "fresh_builder_on_fix": "always",
  "fs_observation": "always",
  "runtime_models": {"planner": "gpt-5"},
  "role_models": {"builder": [{"agent": "codex", "model": "gpt-5.3-codex", "effort": "high"}]},
  "git": {"default_branch": "develop", "commit_preset": "conventional", "push_policy": "feature-only"},
  "hooks": {"validate_done": [{"command": "echo PRIVATE"}]}
}`)
	opts := MigrationOptions{Target: dir}
	r := report(t, opts)
	wantAdd := []string{"fresh_builder_on_fix", "fs_observation", "git", "packs", "role_models", "runtime", "runtime_models"}
	if !slices.Equal(r.AddFields, wantAdd) {
		t.Fatalf("expected add_fields %v, got %v", wantAdd, r.AddFields)
	}
	if !slices.Equal(r.ManualFields, []string{"hooks"}) {
		t.Fatalf("expected only hooks in manual_fields, got %v", r.ManualFields)
	}
}

func TestMigrateIgnoresLegacyFeatureRolePy(t *testing.T) {
	t.Setenv("YAH_RUNTIME", "")
	t.Setenv("ORCA_TERMINAL_HANDLE", "")
	t.Setenv("ORCA_CLI_COMMAND", "")

	dir := t.TempDir()
	migrationFile(t, dir, "docs/agent-workflow/feature_role.py", `MODELS = {
    "researcher": (("claude", "claude-opus-5", "high"),),
    "planner": ("antigravity", "gemini-4-neon", "medium"),
}
`)

	r := report(t, MigrationOptions{Target: dir})
	if slices.Contains(r.AutoFields, "role_models") {
		t.Fatalf("must not auto-populate role_models from feature_role.py, got auto_fields=%v", r.AutoFields)
	}
}

func TestMigrateEnrichesPartialLegacyGitAndSanitizesWorkspaceJsonServices(t *testing.T) {
	// 1. Partial legacy git object in .orca-flow.json without existing .yah.json still gets merged with detected git.*
	dir := t.TempDir()
	migrationFile(t, dir, ".orca-flow.json", `{"git":{"default_branch":"main","push_policy":"deny"}}`)
	migrationFile(t, dir, ".git/HEAD", "ref: refs/heads/main\n")
	migrationFile(t, dir, ".git/config", "[remote \"origin\"]\n\turl = https://github.com/acme/repo.git\n")
	migrationFile(t, dir, ".git/refs/heads/main", "111\n")
	migrationFile(t, dir, "commitlint.config.js", "module.exports = {}\n")

	opts := MigrationOptions{Target: dir}
	r := report(t, opts)
	if !slices.Contains(r.AddFields, "git") || !slices.Contains(r.AutoFields, "git.commit_preset") || !slices.Contains(r.AutoFields, "git.pr") {
		t.Fatalf("expected partial legacy git enriched with detected subfields, add=%v auto=%v", r.AddFields, r.AutoFields)
	}
	opts.Apply = r.Fingerprint
	if !report(t, opts).Applied {
		t.Fatal("apply failed")
	}
	cfg, err := core.LoadGateConfig(dir)
	if err != nil || cfg.Git == nil || cfg.Git.CommitPreset != "conventional" || cfg.Git.PR == nil || cfg.Git.PR.Provider != "github" {
		t.Fatalf("expected merged legacy+detected git config, got %+v %v", cfg, err)
	}

	// 2. Untrusted values in workspace.json (PRIVATE in branch/kind/path/name) must never leak into migrationReport,
	//    and service default_branch resolves from root/service .yah.json.
	parent := t.TempDir()
	wsDir := filepath.Join(parent, "ws")
	svcDir := filepath.Join(parent, "svc")
	migrationFile(t, wsDir, ".yah.json", `{"git":{"default_branch":"develop"}}`)
	migrationFile(t, svcDir, ".yah.json", `{"git":{"default_branch":"trunk"}}`)
	migrationFile(t, wsDir, "workspace.json", `{
  "repos_dir": "repos",
  "repos": {
    "svc": {"path": "../svc", "default_branch": "bad PRIVATE branch", "kind": "PRIVATE"},
    "bad PRIVATE name": {"path": "../PRIVATE", "default_branch": "PRIVATE"}
  }
}`)
	wsRep := report(t, MigrationOptions{Target: wsDir})
	if wsRep.Detected == nil || len(wsRep.Detected.Services) != 1 {
		t.Fatalf("expected only valid service svc, got %+v", wsRep.Detected)
	}
	if wsRep.Detected.Services[0].DefaultBranch != "trunk" {
		t.Fatalf("expected service default_branch=trunk from svc/.yah.json, got %q", wsRep.Detected.Services[0].DefaultBranch)
	}
}

func TestMigrateDetectsDevOpsForCaddyComposeProxyService(t *testing.T) {
	parent := t.TempDir()
	wsDir := filepath.Join(parent, "ws")
	proxyDir := filepath.Join(parent, "proxy")
	migrationFile(t, proxyDir, "docker-compose.yml", "services:\n  caddy:\n    image: caddy:2.9\n")
	migrationFile(t, proxyDir, "Caddyfile", "import sites/*.caddy\n")
	migrationFile(t, proxyDir, "sites/movie.caddy", "example.com {\n  reverse_proxy movie-api:8080\n}\n")
	migrationFile(t, proxyDir, "deploy.sh", "#!/usr/bin/env bash\n")
	migrationFile(t, proxyDir, "ARCHITECTURE.md", "# Proxy\n")
	migrationFile(t, wsDir, "workspace.json", `{
  "repos_dir": "repos",
  "repos": {
    "proxy": {"path": "../proxy", "domain": "edge"}
  }
}`)

	// 1. Multi-repo workspace plan detects proxy as kind=devops with packs=[devops].
	wsRep := report(t, MigrationOptions{Target: wsDir})
	if wsRep.Detected == nil || len(wsRep.Detected.Services) != 1 {
		t.Fatalf("expected 1 detected service, got %+v", wsRep.Detected)
	}
	svc := wsRep.Detected.Services[0]
	if svc.Kind != "devops" || !slices.Equal(svc.Packs, []string{"devops"}) {
		t.Fatalf("expected proxy detected as devops, got kind=%q packs=%v", svc.Kind, svc.Packs)
	}

	// 2. Service-level --config-only auto-fills packs=["devops"].
	svcRep := report(t, MigrationOptions{Target: proxyDir, ConfigOnly: true})
	if svcRep.Detected == nil || !slices.Equal(svcRep.Detected.Packs, []string{"devops"}) {
		t.Fatalf("expected proxy config-only packs=[devops], got %+v", svcRep.Detected)
	}
	if !slices.Contains(svcRep.AutoFields, "packs") {
		t.Fatalf("expected packs in auto_fields, got %v", svcRep.AutoFields)
	}
}

func TestMigrationSuggestsGitFlowPreset(t *testing.T) {
	for preset, branches := range map[string][]string{"gitflow": {"develop", "release/v1"}, "release": {"release/v2"}, "env": {"dev", "stage"}} {
		dir := initGitProject(t, t.TempDir())
		git := core.NewExecGitRunner()
		for _, branch := range branches {
			if _, err := git.Run(t.Context(), dir, "branch", branch); err != nil {
				t.Fatal(err)
			}
		}
		_, signals := detectGitPolicy(dir, false, nil, nil)
		if !strings.Contains(strings.Join(signals, " "), "Рекомендуемая схема веток: "+preset) {
			t.Fatal(signals)
		}
		fields, err := GitFlowPreset(preset, PrimaryBranchForPreset(dir, preset), false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ApplySyncUpgrade(dir, SyncUpgradeInput{RootGitPreset: fields}); err != nil {
			t.Fatal(err)
		}
		cfg, err := core.LoadGateConfig(dir)
		if err != nil || cfg.EffectiveGit().DefaultType() != "feature" {
			t.Fatal(err, cfg)
		}
	}

	// Workspace with plain `main` root still surfaces preset hint from child service branches.
	wsRoot := initGitProject(t, t.TempDir())
	svcDir := initGitProject(t, filepath.Join(wsRoot, "svc"))
	git := core.NewExecGitRunner()
	for _, b := range []string{"develop", "release/v1"} {
		if _, err := git.Run(t.Context(), svcDir, "branch", b); err != nil {
			t.Fatal(err)
		}
	}
	_, wsSignals := detectGitPolicy(wsRoot, true, []string{svcDir}, nil)
	if !strings.Contains(strings.Join(wsSignals, " "), "Рекомендуемая схема веток: gitflow") {
		t.Fatalf("expected workspace signals to include child service preset hint, got %v", wsSignals)
	}
}

func TestMigrationV030BranchesNoBranchTemplateAndRecommendedPreset(t *testing.T) {
	dir := initGitProject(t, t.TempDir())
	git := core.NewExecGitRunner()
	for _, b := range []string{"develop", "release/v1"} {
		if _, err := git.Run(t.Context(), dir, "branch", b); err != nil {
			t.Fatal(err)
		}
	}
	migrationFile(t, dir, ".yah.json", `{"git":{"default_branch":"main","branches":{"main":{},"develop":{},"feature":{"branch":"feature/{slug}","into":"develop","default":true}}}}`)
	opts := MigrationOptions{Target: dir}
	r := report(t, opts)
	if r.Detected == nil || r.Detected.Git == nil || r.Detected.Git.RecommendedPreset != "gitflow" {
		t.Fatalf("expected recommended_preset=gitflow, got %+v", r.Detected)
	}
	if slices.Contains(r.AutoFields, "git.branch_template") {
		t.Fatalf("unexpected git.branch_template when git.branches already defines tasks: %v", r.AutoFields)
	}
	opts.Apply = r.Fingerprint
	if !report(t, opts).Applied {
		t.Fatal("apply failed")
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".yah.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "recommended_preset") || strings.Contains(string(raw), "branch_template") {
		t.Fatalf("unexpected recommended_preset or branch_template in .yah.json: %s", string(raw))
	}
	if _, err := core.LoadGateConfig(dir); err != nil {
		t.Fatalf("LoadGateConfig failed: %v", err)
	}

	// Non-trunk preset without git.branches must add git.branches guidance to agent_analyze.
	dir2 := initGitProject(t, t.TempDir())
	if _, err := git.Run(t.Context(), dir2, "branch", "release/v2"); err != nil {
		t.Fatal(err)
	}
	r2 := report(t, MigrationOptions{Target: dir2})
	if r2.Detected == nil || r2.Detected.Git == nil || r2.Detected.Git.RecommendedPreset != "release" {
		t.Fatalf("expected recommended_preset=release, got %+v", r2.Detected)
	}
	if !strings.Contains(strings.Join(r2.AgentAnalyze, "\n"), "пресет release") {
		t.Fatalf("expected git.branches task in agent_analyze, got %v", r2.AgentAnalyze)
	}
	opts2 := MigrationOptions{Target: dir2, Apply: r2.Fingerprint}
	if !report(t, opts2).Applied {
		t.Fatal("apply dir2 failed")
	}
	raw2, err := os.ReadFile(filepath.Join(dir2, ".yah.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw2), "recommended_preset") {
		t.Fatalf("recommended_preset leaked into .yah.json: %s", string(raw2))
	}
}

func TestMigrationCompatibleCouncilAndLegacyEmbeddedDocs(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, ".orca-gates.json", `{"embedded_docs":true,"council":{"members":[{"cli":"codex","lens":"critic"}],"timeout_seconds":120}}`)
	r := report(t, MigrationOptions{Target: dir, ConfigOnly: true})
	if !slices.Equal(r.AddFields, []string{"council"}) {
		t.Fatalf("expected only council in add_fields, got add=%v manual=%v", r.AddFields, r.ManualFields)
	}
	if !slices.Equal(r.ManualFields, []string{"embedded_docs"}) {
		t.Fatalf("expected legacy embedded_docs in manual_fields, got %v", r.ManualFields)
	}

	dirBad := t.TempDir()
	migrationFile(t, dirBad, ".orca-gates.json", `{"embedded_docs":"yes","council":{"members":[{"cli":"unknown"}]}}`)
	rBad := report(t, MigrationOptions{Target: dirBad, ConfigOnly: true})
	if !slices.Equal(rBad.ManualFields, []string{"council", "embedded_docs"}) {
		t.Fatalf("expected invalid council and embedded_docs in manual_fields, got add=%v manual=%v", rBad.AddFields, rBad.ManualFields)
	}
}

func TestMigrationLegacyEmbeddedDocsInstallsTemplatesWarnsAndDetectsLegacyCLI(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, ".yah.json", `{"embedded_docs":true,"routine_checks":["go test ./..."]}`)
	migrationFile(t, dir, "scripts/ci.sh", "#!/bin/sh\nSECRET=PRIVATE\nyah setup\nyah runtime\nyah secrets\nyah slop-check\nyah role planner foo --profile fast\n")

	r := report(t, MigrationOptions{Target: dir})
	if len(r.Templates) == 0 {
		t.Fatalf("expected templates planned for external project even with embedded_docs:true")
	}
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "embedded_docs") {
		t.Fatalf("expected warning about removed embedded_docs mode, got %v", r.Warnings)
	}
	if r.Detected == nil || len(r.Detected.LegacyCLI) != 1 || r.Detected.LegacyCLI[0].Path != "scripts/ci.sh" {
		t.Fatalf("expected legacy_cli detection for scripts/ci.sh, got %+v", r.Detected)
	}
	for _, want := range []string{"yah setup -> yah install", "yah runtime -> yah info runtime", "yah secrets -> yah ext secrets", "yah slop-check -> yah gates slop", "--profile (removed in v0.3.0)"} {
		if !slices.Contains(r.Detected.LegacyCLI[0].Markers, want) {
			t.Fatalf("missing marker %q in %v", want, r.Detected.LegacyCLI[0].Markers)
		}
	}
	analyze := strings.Join(r.AgentAnalyze, "\n")
	for _, want := range []string{"legacy_cli", "council", ".yah/slop.json"} {
		if !strings.Contains(analyze, want) {
			t.Fatalf("missing %q in agent_analyze: %v", want, r.AgentAnalyze)
		}
	}
	if strings.Contains(analyze, "embedded_docs:") {
		t.Fatalf("agent_analyze must not suggest embedded_docs, got %v", r.AgentAnalyze)
	}

	opts := MigrationOptions{Target: dir, Apply: r.Fingerprint}
	if !report(t, opts).Applied {
		t.Fatal("apply failed")
	}
	if _, err := os.Stat(filepath.Join(dir, "docs/agent-workflow")); err != nil {
		t.Fatalf("docs/agent-workflow should be created for external project: %v", err)
	}
	rawCfg, _ := os.ReadFile(filepath.Join(dir, ".yah.json"))
	if !strings.Contains(string(rawCfg), `"embedded_docs": true`) && !strings.Contains(string(rawCfg), `"embedded_docs":true`) {
		t.Fatalf("expected embedded_docs not silently removed from .yah.json, got:\n%s", string(rawCfg))
	}

	// External project AGENTS.md with only `yah doc` does NOT satisfy agents_entrypoint.
	migrationFile(t, dir, "AGENTS.md", "Read `yah doc orchestrator` and `yah doc roles`.\n")
	r2 := report(t, MigrationOptions{Target: dir})
	if !slices.Contains(r2.Missing, "agents_entrypoint") {
		t.Fatalf("external project should require docs/agent-workflow links in AGENTS.md, got missing=%v", r2.Missing)
	}
	if !strings.Contains(strings.Join(r2.AgentAnalyze, "\n"), "critical-thinking") {
		t.Fatalf("expected critical-thinking hint in agent_analyze, got %v", r2.AgentAnalyze)
	}

	// Self-host skips templates and accepts `yah doc` in AGENTS.md.
	selfDir := t.TempDir()
	migrationFile(t, selfDir, "go.mod", "module yah\n")
	migrationFile(t, selfDir, "internal/templates/files/AGENTS.md", "source\n")
	migrationFile(t, selfDir, "AGENTS.md", "Read `yah doc orchestrator` and `yah doc roles`.\n")
	rSelf := report(t, MigrationOptions{Target: selfDir})
	if len(rSelf.Templates) != 0 {
		t.Fatalf("self-host must skip templates, got %+v", rSelf.Templates)
	}
	if slices.Contains(rSelf.Missing, "agents_entrypoint") {
		t.Fatalf("self-host yah doc entrypoint should satisfy agents_entrypoint, got %v", rSelf.Missing)
	}
}

func TestMigrationAddFieldsSuppressesAgentAnalyzeDuplicatesAndScansYahJSON(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, ".orca-gates.json", `{"council":{"members":[{"cli":"codex","lens":"critic"}]},"git":{"branches":{"main":{},"feature":{"branch":"feature/{slug}","into":"main"}}}}`)
	migrationFile(t, dir, "AGENTS.md", "Read `docs/agent-workflow/role-orchestrator.md` and `docs/agent-workflow/roles.md`, plus `critical-thinking.md`.\n")
	migrationFile(t, dir, ".yah.json", `{"routine_checks":["echo PRIVATE && yah slop-check README.md"]}`)

	r := report(t, MigrationOptions{Target: dir})
	if !slices.Contains(r.AddFields, "council") {
		t.Fatalf("expected council in add_fields, got %v", r.AddFields)
	}
	analyze := strings.Join(r.AgentAnalyze, "\n")
	if strings.Contains(analyze, "council:") || strings.Contains(analyze, "git.branches:") {
		t.Fatalf("expected add_fields to suppress duplicate agent_analyze items, got %v", r.AgentAnalyze)
	}
	if r.Detected == nil || len(r.Detected.LegacyCLI) != 1 || r.Detected.LegacyCLI[0].Path != ".yah.json" {
		t.Fatalf("expected legacy_cli detection in .yah.json, got %+v", r.Detected)
	}

	// --config-only must not emit root-level harness tasks (council, AGENTS.md, .yah/slop.json, embedded_docs).
	svcDir := t.TempDir()
	migrationFile(t, svcDir, ".orca-gates.json", `{"routine_checks":["go test ./..."]}`)
	rSvc := report(t, MigrationOptions{Target: svcDir, ConfigOnly: true})
	svcAnalyze := strings.Join(rSvc.AgentAnalyze, "\n")
	for _, forbidden := range []string{"council:", "AGENTS.md", ".yah/slop.json", "embedded_docs:"} {
		if strings.Contains(svcAnalyze, forbidden) {
			t.Fatalf("unexpected root-level task %q in --config-only agent_analyze: %v", forbidden, rSvc.AgentAnalyze)
		}
	}
}

func TestDetectRoutineChecksMonorepoDepth2AndHeavyBuild(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, "apps/web/package.json", `{"scripts":{"typecheck":"tsc --noEmit"}}`)
	migrationFile(t, dir, "apps/web/pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
	migrationFile(t, dir, "services/api/Cargo.toml", "[package]\nname = \"api\"\n")
	// Unsafe subdir name (space) must be skipped.
	migrationFile(t, dir, "apps/bad dir/package.json", `{"scripts":{"test":"vitest"}}`)

	got := DetectRoutineChecks(dir)
	if !got.HeavyBuild || got.TimeoutSeconds != 180 {
		t.Fatalf("expected HeavyBuild=true and TimeoutSeconds=180, got %+v", got)
	}
	want := []string{
		"(cd apps/web && pnpm run typecheck)",
		"(cd services/api && cargo check)",
		"(cd services/api && cargo test)",
	}
	if !slices.Equal(got.Checks, want) {
		t.Fatalf("got checks %v, want %v", got.Checks, want)
	}
}

func TestDetectHookCandidates(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, ".husky/pre-commit", "#!/bin/sh\nnpm test\n")
	migrationFile(t, dir, "buf.yaml", "version: v1\n")

	cands := DetectHookCandidates(dir)
	if len(cands) != 2 {
		t.Fatalf("expected 2 hook candidates, got %+v", cands)
	}
	var sources []string
	for _, c := range cands {
		sources = append(sources, c.Source)
	}
	if !slices.Contains(sources, ".husky/pre-commit") || !slices.Contains(sources, "buf.yaml") {
		t.Fatalf("unexpected hook candidate sources: %v", sources)
	}
}

func TestMigrateNormalizesLegacyAgentAndModelIDsIdempotently(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, ".yah.json", `{
		"config_version": 1,
		"embedded_docs": true,
		"custom_keep": {"nested": 42},
		"runtime_models": {
			"builder": {"model": "gpt-6.3-astra", "effort": "high"},
			"planner": "gpt-5"
		},
		"role_models": {
			"builder": [{"agent": "agy", "model": "gemini-4-neon-xhigh"}]
		},
		"council": {
			"timeout_seconds": 180,
			"members": [
				{"cli": "agy", "model": "gemini-4-neon-high", "lens": "minimalist"},
				{"agent": "opencode", "model": "opencode-go/glm-5.4#high", "lens": "critic"}
			]
		},
		"git": {"branches": {"main": {"tags": "v*"}, "feature": {"branch": "feature/{slug}", "into": "main", "default": true}}}
	}`)

	r1 := report(t, MigrationOptions{Target: dir, ConfigOnly: true})
	if len(r1.NormalizedFields) == 0 {
		t.Fatalf("expected normalized_fields in plan, got %+v", r1)
	}
	for _, want := range []string{"council.members[].cli", "council.members[].model", "role_models.builder[].agent", "role_models.builder[].model"} {
		if !slices.Contains(r1.NormalizedFields, want) {
			t.Fatalf("missing %q in normalized_fields: %v", want, r1.NormalizedFields)
		}
	}
	if len(r1.Warnings) == 0 || !strings.Contains(strings.Join(r1.Warnings, "\n"), "устаревшие идентификаторы") {
		t.Fatalf("expected warning about legacy IDs, got %v", r1.Warnings)
	}
	if count := strings.Count(strings.Join(r1.AgentAnalyze, "\n"), "normalized_fields:"); count != 1 {
		t.Fatalf("expected exactly 1 normalized_fields entry in agent_analyze, got %d: %v", count, r1.AgentAnalyze)
	}
	if r1.Fingerprint == "" {
		t.Fatal("expected non-empty fingerprint")
	}

	rApply := report(t, MigrationOptions{Target: dir, ConfigOnly: true, Apply: r1.Fingerprint})
	if !rApply.Applied {
		t.Fatal("expected Applied=true")
	}

	rawAfter, err := os.ReadFile(filepath.Join(dir, ".yah.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(rawAfter)
	if strings.Contains(s, `"cli"`) || strings.Contains(s, `"agy"`) || strings.Contains(s, `gemini-4-neon-high`) || strings.Contains(s, `gemini-4-neon-xhigh`) {
		t.Fatalf("expected legacy fields removed in-place, got:\n%s", s)
	}
	if !strings.Contains(s, `"custom_keep"`) {
		t.Fatalf("expected custom_keep preserved, got:\n%s", s)
	}

	// Second --plan must be completely idempotent (no normalized_fields).
	r2 := report(t, MigrationOptions{Target: dir, ConfigOnly: true})
	if len(r2.NormalizedFields) != 0 {
		t.Fatalf("expected idempotent second plan without normalized_fields, got %v", r2.NormalizedFields)
	}
}
