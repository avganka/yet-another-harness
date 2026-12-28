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

	"github.com/alexkalmuk/ai-harness/internal/core"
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
	write(".agent-flow.json", `{"timeout_seconds":45,"custom":9007199254740993,"git":{"fetch_before_branch":false}}`)
	write("AGENTS.md", "house rules")
	write("docs/agent-workflow/flow.py", "legacy")
	write("docs/agent-workflow/gates.py", "custom")
	write("docs/agent-workflow/installed-files.txt", core.BytesDigest([]byte("legacy"))+" docs/agent-workflow/flow.py\n")
	opts := MigrationOptions{Target: dir, Profile: "minimal"}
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
	for _, rel := range []string{"PRIVATE", "docs/agent-workflow/flow.py", ".agents/skills/migrate/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s", rel)
		}
	}
	for rel, want := range map[string]string{"AGENTS.md": "house rules", "docs/agent-workflow/gates.py": "custom", ".agent-flow.json": "9007199254740993"} {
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
	// Standard profile installs the optional migrate skill alongside other utility skills.
	stdDir := t.TempDir()
	stdOpts := MigrationOptions{Target: stdDir, Profile: "standard"}
	stdOpts.Apply = report(t, stdOpts).Fingerprint
	if !report(t, stdOpts).Applied {
		t.Fatal("standard apply failed")
	}
	if b, err := os.ReadFile(filepath.Join(stdDir, ".agents/skills/migrate/SKILL.md")); err != nil || !strings.Contains(string(b), "name: migrate") {
		t.Fatalf("standard profile missing migrate skill: %v", err)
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
	for _, p := range []string{filepath.Join(dst, ".agents"), filepath.Join(dst, ".agent-flow.json"), filepath.Join(src, ".agent-flow.json")} {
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
	for _, p := range []string{"AGENTS.md", ".agent-flow.json"} {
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

func TestMigrateWorkspaceFlagSelectsFullProfile(t *testing.T) {
	dir := t.TempDir()
	migrationFile(t, dir, "AGENTS.md", "# Custom multi-repo harness\n")
	if err := Migrate(MigrationOptions{Target: dir, Workspace: true, ConfigOnly: true}, io.Discard); err == nil {
		t.Fatal("expected error for --workspace + --config-only")
	}
	r := report(t, MigrationOptions{Target: dir, Workspace: true})
	if !r.Workspace || r.Profile != "full" {
		t.Fatalf("expected workspace=true profile=full, got %+v", r)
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
	cfgPath := filepath.Join(dir, ".agent-flow.json")
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("expected .agent-flow.json mode 0644, got %o", info.Mode().Perm())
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
