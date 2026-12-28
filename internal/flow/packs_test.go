package flow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"yah/internal/core"
	"yah/internal/flow"
	"yah/internal/role"
	"yah/internal/workspace"
)

type stubPlannerOrca struct{}

func (s stubPlannerOrca) Executable() (string, error) { return "/fake/orca", nil }
func (s stubPlannerOrca) JSON(_ context.Context, _ string, _ ...string) (map[string]any, error) {
	return map[string]any{
		"agents": []any{
			map[string]any{
				"title":         "Planner · cross-pack",
				"kind":          "chat",
				"agent":         "codex",
				"orcaSessionId": "planner-sid",
				"worktreeId":    "wt1",
			},
		},
	}, nil
}

func TestFlowBuildMultiRepoUnionsAffectedPacks(t *testing.T) {
	base := t.TempDir()
	wsDir := initNamedGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{
		"README.md": "ws\n",
	})
	apiDir := initNamedGitRepo(t, filepath.Join(base, "api"), "main", map[string]string{
		"go.mod": "module example.com/api\n\nrequire github.com/gin-gonic/gin v1.10.0\n",
	})
	webDir := initNamedGitRepo(t, filepath.Join(base, "web"), "main", map[string]string{
		"package.json": `{"dependencies":{"react":"^19.0.0"}}`,
	})

	git := core.NewExecGitRunner()
	ctx := context.Background()
	if _, _, _, err := workspace.InitWorkspaceFile(wsDir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.EnsureGitignore(wsDir); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.AddReposBulk(ctx, git, wsDir, []string{apiDir, webDir}, workspace.AddRepoOptions{}); err != nil {
		t.Fatal(err)
	}

	// Switch workspace to feature branch and write analysis/spec affecting both api and web.
	if _, err := git.Run(ctx, wsDir, "checkout", "-b", "feature/cross-pack"); err != nil {
		t.Fatal(err)
	}
	wsHead, err := git.Run(ctx, wsDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	featDir := filepath.Join(wsDir, "docs", "features", "cross-pack")
	if err := os.MkdirAll(featDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(featDir, "analysis.md"), []byte("- Базовый SHA всей фичи — "+wsHead+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	specText := "# Спецификация\n\n- Ревизия — 1\n- Состояние — черновик\n- Затронутые репозитории — api, web\n\n## Критерии приёмки\n- [ ] Работает на API и Web\n"
	if err := os.WriteFile(filepath.Join(featDir, "spec.md"), []byte(specText), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := workspace.LoadConfig(ctx, git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	store := core.NewFileStateStore(git)
	// Simulate Planner started initially with only --pack backend.
	if err := core.RememberPacks(ctx, store, wsDir, "cross-pack", []string{"backend"}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	hctx := core.NewContext(wsDir, git, stubPlannerOrca{}, workspace.NewWorkspaceRepoScope(wsDir, cfg), store, core.DefaultGateConfig())
	hctx.Stdout = &out

	if err := flow.Run(ctx, hctx, flow.Options{Slug: "cross-pack", Action: "proposal"}); err != nil {
		t.Fatalf("proposal: %v", err)
	}
	var prop map[string]any
	if err := json.Unmarshal(out.Bytes(), &prop); err != nil {
		t.Fatalf("parse proposal: %v", err)
	}
	draft := prop["draft"].(string)

	var dispatchedPacks []string
	if err := flow.Run(ctx, hctx, flow.Options{
		Slug:   "cross-pack",
		Action: "build",
		Arg:    draft,
		DispatchFn: func(_ context.Context, _ *core.Context, opts role.LaunchOptions) (map[string]any, error) {
			if opts.StateOverride != nil {
				dispatchedPacks = append([]string(nil), opts.StateOverride.Packs...)
			}
			return map[string]any{"delivery": "sent"}, nil
		},
	}); err != nil {
		t.Fatalf("build: %v", err)
	}

	want := []string{"backend", "frontend"}
	if !reflect.DeepEqual(dispatchedPacks, want) {
		t.Fatalf("dispatched state packs = %v, want %v", dispatchedPacks, want)
	}

	_, _ = workspace.RemoveMountedWorktrees(ctx, git, wsDir, nil, false)
}
