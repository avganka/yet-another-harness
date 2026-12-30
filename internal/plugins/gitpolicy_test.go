package plugins_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/plugins"
)

func initPolicyRepo(t *testing.T, branch string) (string, core.GitRunner, string) {
	t.Helper()
	ctx := context.Background()
	git := core.NewExecGitRunner()
	dir := t.TempDir()
	if _, err := git.Run(ctx, dir, "init", "-b", "develop"); err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, dir, "config", "user.email", "test@example.com")
	_, _ = git.Run(ctx, dir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, dir, "add", "README.md")
	if _, err := git.Run(ctx, dir, "commit", "-m", "chore: initial commit"); err != nil {
		t.Fatal(err)
	}
	base, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "checkout", "-b", branch); err != nil {
		t.Fatal(err)
	}
	return dir, git, base
}

func TestGitConfigTemplatesAndHelpers(t *testing.T) {
	g := (core.GitConfig{
		BranchTemplate: "feature/{ticket}-{slug}",
		TicketPattern:  `[A-Z]+-[0-9]+`,
		CommitPreset:   "conventional",
	}).Normalized()

	if got := g.RenderBranchName("csv-export", "PROJ-42"); got != "feature/PROJ-42-csv-export" {
		t.Fatalf("unexpected branch with ticket: %q", got)
	}
	if got := g.RenderBranchName("csv-export", ""); got != "feature/csv-export" {
		t.Fatalf("unexpected branch without ticket: %q", got)
	}
	if got := g.ExtractTicket("feature/PROJ-42-csv-export"); got != "PROJ-42" {
		t.Fatalf("expected PROJ-42, got %q", got)
	}
	if got := core.RenderMessageTemplate("[{ticket}] {title}", map[string]string{"ticket": "PROJ-42", "title": "Export CSV"}); got != "[PROJ-42] Export CSV" {
		t.Fatalf("unexpected title with ticket: %q", got)
	}
	if got := core.RenderMessageTemplate("[{ticket}] {title}", map[string]string{"ticket": "", "title": "Export CSV"}); got != "Export CSV" {
		t.Fatalf("unexpected title without ticket: %q", got)
	}
	if g.ShouldCommitArtifacts("pr") {
		t.Fatalf("expected commit_artifacts=local-only to skip artifacts on pr")
	}
	if !g.ShouldCommitArtifacts("local-merge") {
		t.Fatalf("expected commit_artifacts=local-only to commit artifacts on local-merge")
	}
}

func TestGitPolicyValidateCommitsAndTicket(t *testing.T) {
	ctx := context.Background()
	dir, git, base := initPolicyRepo(t, "feature/PROJ-123-csv-export")

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, dir, "add", "a.txt")
	_, _ = git.Run(ctx, dir, "commit", "-m", "bad commit message")
	badEnd, _ := git.Run(ctx, dir, "rev-parse", "HEAD")

	g := (core.GitConfig{
		DefaultBranch:         "develop",
		TicketPattern:         `[A-Z]+-[0-9]+`,
		RequireTicketInBranch: true,
		RequireTicketInCommit: true,
		BranchPattern:         `^(feature|fix)/[A-Z]+-[0-9]+-[a-z0-9-]+$`,
		CommitPreset:          "conventional",
		CommitExample:         "feat(export): [PROJ-123] add csv output",
	}).Normalized()

	err := plugins.CheckGitPolicyForRepo(ctx, git, dir, "", "feature/PROJ-123-csv-export", base, badEnd, "PROJ-123", g)
	if err == nil {
		t.Fatalf("expected commit policy violation")
	}
	if !strings.Contains(err.Error(), "bad commit message") || !strings.Contains(err.Error(), "PROJ-123") || !strings.Contains(err.Error(), "Пример корректного сообщения") {
		t.Fatalf("unexpected error text: %v", err)
	}

	// Amend commit to match Conventional Commits + ticket ID.
	if _, err := git.Run(ctx, dir, "commit", "--amend", "-m", "feat(export): [PROJ-123] add csv output"); err != nil {
		t.Fatal(err)
	}
	goodEnd, _ := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err := plugins.CheckGitPolicyForRepo(ctx, git, dir, "", "feature/PROJ-123-csv-export", base, goodEnd, "PROJ-123", g); err != nil {
		t.Fatalf("expected valid commit to pass, got: %v", err)
	}

	// Invalid branch name should fail even when commits are valid.
	if err := plugins.CheckGitPolicyForRepo(ctx, git, dir, "", "feature/no-ticket", base, goodEnd, "PROJ-123", g); err == nil {
		t.Fatalf("expected invalid branch name to fail")
	}
}

func TestGitPolicyPromptInjection(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := core.DefaultGateConfig()
	cfg.Git = &core.GitConfig{
		DefaultBranch:         "develop",
		TicketPattern:         `[A-Z]+-[0-9]+`,
		RequireTicketInBranch: true,
		RequireTicketInCommit: true,
		CommitPreset:          "conventional",
		CommitExample:         "feat(api): [PROJ-9] add endpoint",
		PushPolicy:            "feature-only",
		FinishMode:            "pr",
		PR: &core.PRConfig{
			Provider:     "gitlab",
			Squash:       true,
			DeleteBranch: true,
		},
		RulesNote: "Работаем по GitFlow от develop.",
	}
	norm := cfg.Git.Normalized()
	cfg.Git = &norm

	hctx := core.NewContext(dir, core.NewExecGitRunner(), nil, core.NewSingleRepoScope(dir, "develop"), nil, cfg)
	if err := hctx.Register(plugins.NewGitPolicyPlugin()); err != nil {
		t.Fatal(err)
	}

	ev := &core.PromptEvent{Role: "builder", Slug: "auth-fix", Branch: "feature/PROJ-9-auth-fix", Ticket: "PROJ-9"}
	if err := hctx.Hooks.EmitPromptStatic(ctx, hctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := hctx.Hooks.EmitPromptDynamic(ctx, hctx, ev); err != nil {
		t.Fatal(err)
	}
	if len(ev.StaticSections) != 1 {
		t.Fatalf("expected 1 static section, got %d", len(ev.StaticSections))
	}
	staticText := ev.StaticSections[0].Content
	for _, want := range []string{"`develop`", "conventional", "feature-only", "squash", "delete-branch", "GitFlow от develop"} {
		if !strings.Contains(staticText, want) {
			t.Fatalf("expected %q in static policy prompt, got:\n%s", want, staticText)
		}
	}
	if len(ev.DynamicSections) != 1 || !strings.Contains(ev.DynamicSections[0].Content, "PROJ-9") {
		t.Fatalf("expected ticket PROJ-9 in dynamic section, got: %+v", ev.DynamicSections)
	}
}

func TestGitPolicyInheritance(t *testing.T) {
	dir := t.TempDir()
	load := func(body string) *core.GitConfig {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := core.LoadGateConfig(dir)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Git
	}
	ws := load(`{"git":{"finish_mode":"pr","push_policy":"feature-only","sync_strategy":"rebase","require_ticket_in_commit":true,"pr":{"auto_merge":true,"squash":true}}}`)
	local := load(`{"git":{"fetch_before_branch":false,"require_ticket_in_commit":false,"pr":{"auto_merge":false}}}`)
	g := core.MergeGitConfig(ws, local)
	if !ws.FetchEnabled() || g.FetchEnabled() || g.RequireTicketInCommit || g.PR.AutoMerge || !g.PR.Squash || g.FinishMode != "pr" || g.SyncStrategy != "rebase" || g.PushPolicy != "feature-only" {
		t.Fatal(g)
	}
	if err := plugins.CheckBranchPolicy("feature/APP-420-demo", "APP-42", core.GitConfig{RequireTicketInBranch: true}, ""); err == nil {
		t.Fatal("partial ticket accepted")
	}

	// ResolveTargetGitConfig must honor target.DefaultBranch (e.g. from workspace.local.json override)
	// even when local .yah.json defines git.default_branch.
	svcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(svcDir, ".yah.json"), []byte(`{"git":{"default_branch":"develop"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	resolved, hasPolicy, err := plugins.ResolveTargetGitConfig(core.DefaultGateConfig(), core.RepoTarget{
		Name:          "svc",
		MainPath:      svcDir,
		DefaultBranch: "local-override-branch",
	})
	if err != nil || !hasPolicy || resolved.DefaultBranch != "local-override-branch" {
		t.Fatalf("expected target.DefaultBranch override respected, got branch=%q hasPolicy=%v err=%v", resolved.DefaultBranch, hasPolicy, err)
	}
}

func TestCompactGitGraphPrompts(t *testing.T) {
	cfg := core.GateConfig{Git: &core.GitConfig{
		RequireTicketInCommit: true,
		Branches:              map[string]core.BranchConfig{"feature": {Branch: "feature/{slug}", Into: "release"}, "release": {Branch: "release/v*"}},
	}}
	h := core.NewContext(t.TempDir(), nil, nil, nil, nil, cfg)
	if err := h.Register(plugins.NewGitPolicyPlugin()); err != nil {
		t.Fatal(err)
	}
	wantStatic := map[string]string{
		"planner": "feature → release/v*",
		"builder": "Без прямых коммитов и push в защищённые ветки. В сообщениях коммитов указывай ID задачи.",
	}
	wantDynamic := map[string]string{
		"researcher": "",
		"reviewer":   "feature/x → release/v3",
		"planner":    "work_type=feature target_branch=release/v3",
		"builder":    "feature/x",
	}
	for role, want := range wantDynamic {
		ev := &core.PromptEvent{Role: role, Branch: "feature/x", State: &core.FlowState{WorkType: "feature", TargetBranch: "release/v3"}}
		if err := h.Hooks.EmitPromptStatic(t.Context(), h, ev); err != nil {
			t.Fatal(err)
		}
		if err := h.Hooks.EmitPromptDynamic(t.Context(), h, ev); err != nil {
			t.Fatal(err)
		}
		if ws, ok := wantStatic[role]; ok {
			if len(ev.StaticSections) != 1 || ev.StaticSections[0].Content != ws {
				t.Fatalf("role %s static: got %+v, want %q", role, ev.StaticSections, ws)
			}
		} else if len(ev.StaticSections) != 0 {
			t.Fatalf("role %s expected no static sections, got %+v", role, ev.StaticSections)
		}
		if want == "" {
			if len(ev.DynamicSections) != 0 {
				t.Fatal(ev)
			}
		} else if len(ev.DynamicSections) != 1 || ev.DynamicSections[0].Content != want {
			t.Fatalf("role %s dynamic: got %+v, want %q", role, ev.DynamicSections, want)
		}
	}
}

func TestBuilderStaticPolicyAndTaskLineTicketAndRepoTargets(t *testing.T) {
	cfg := core.GateConfig{Git: &core.GitConfig{
		CommitPreset:          "conventional",
		CommitPattern:         "^feat\\({ticket}\\):",
		CommitExample:         "feat(PROJ-12): add login",
		RequireTicketInCommit: true,
		Branches:              map[string]core.BranchConfig{"feature": {Branch: "feature/{ticket}-{slug}", Into: "main"}, "main": {}},
	}}
	h := core.NewContext(t.TempDir(), nil, nil, nil, nil, cfg)
	if err := h.Register(plugins.NewGitPolicyPlugin()); err != nil {
		t.Fatal(err)
	}
	evBuilder := &core.PromptEvent{Role: "builder", Branch: "feature/PROJ-12-login", Ticket: "PROJ-12", State: &core.FlowState{WorkType: "feature", TargetBranch: "main", Ticket: "PROJ-12"}}
	if err := h.Hooks.EmitPromptStatic(t.Context(), h, evBuilder); err != nil {
		t.Fatal(err)
	}
	if err := h.Hooks.EmitPromptDynamic(t.Context(), h, evBuilder); err != nil {
		t.Fatal(err)
	}
	staticBody := evBuilder.StaticSections[0].Content
	if !strings.Contains(staticBody, "В сообщениях коммитов указывай ID задачи") || !strings.Contains(staticBody, "Пример: feat(PROJ-12): add login") {
		t.Fatalf("builderStaticPolicy lost ticket requirement or example: %q", staticBody)
	}
	if !strings.Contains(evBuilder.DynamicSections[0].Content, "PROJ-12") {
		t.Fatalf("builder dynamic missing ticket: %+v", evBuilder.DynamicSections)
	}

	// Planner in workspace before targets are materialized must preserve RepoTargets and ticket.
	wsScope := &mockScope{isWS: true}
	hWS := core.NewContext(t.TempDir(), nil, nil, wsScope, nil, cfg)
	if err := hWS.Register(plugins.NewGitPolicyPlugin()); err != nil {
		t.Fatal(err)
	}
	evPlanner := &core.PromptEvent{
		Role: "planner",
		State: &core.FlowState{
			WorkType:     "feature",
			TargetBranch: "main",
			Ticket:       "PROJ-12",
			RepoTargets:  map[string]string{"api": "release/v1", "web": "main"},
		},
	}
	if err := hWS.Hooks.EmitPromptDynamic(t.Context(), hWS, evPlanner); err != nil {
		t.Fatal(err)
	}
	dyn := evPlanner.DynamicSections[0].Content
	if !strings.Contains(dyn, "ticket=PROJ-12") || !strings.Contains(dyn, "targets=api=release/v1,web=main") {
		t.Fatalf("planner dynamic missing ticket or repo targets: %q", dyn)
	}
}

type mockScope struct {
	core.RepoScope
	isWS bool
}

func (m *mockScope) IsWorkspace() bool { return m.isWS }
func (m *mockScope) Targets(_ *core.FlowState, _ map[string]string, _, _ string) []core.RepoTarget {
	return nil
}
