package flow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/ext"
	"github.com/alexkalmuk/ai-harness/internal/flow"
	"github.com/alexkalmuk/ai-harness/internal/plugins"
	"github.com/alexkalmuk/ai-harness/internal/role"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

func initNamedGitRepo(t *testing.T, dir, branch string, files map[string]string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git := core.NewExecGitRunner()
	ctx := context.Background()
	for _, args := range [][]string{
		{"init", "-b", branch},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(content), 0o644)
	}
	_, _ = git.Run(ctx, dir, "add", ".")
	_, _ = git.Run(ctx, dir, "commit", "-m", "init")
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return r
	}
	return dir
}

type workspaceRemote struct {
	core.GitRunner
	url string
}

func (g workspaceRemote) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if len(args) > 1 && args[0] == "remote" && args[1] == "get-url" {
		return g.url, nil
	}
	return g.GitRunner.Run(ctx, dir, args...)
}
func TestMultiRepoLifecycleConflictSyncAndMerge(t *testing.T) {
	t.Run("local", func(t *testing.T) { workspaceLifecycle(t, false) })
	t.Run("pr", func(t *testing.T) { workspaceLifecycle(t, true) })
}
func workspaceLifecycle(t *testing.T, pr bool) {
	base := t.TempDir()
	wsMain := initNamedGitRepo(t, filepath.Join(base, "ws-main"), "main", map[string]string{
		"README.md": "workspace\n",
	})
	apiMain := initNamedGitRepo(t, filepath.Join(base, "api"), "main", map[string]string{
		".agent-flow.json": `{"git":{"branch_template":"fix/{slug}","branch_pattern":"^fix/"}}`,
		"api.go":           "package api\nfunc Hello() string { return \"v1\" }\n",
	})
	webMain := initNamedGitRepo(t, filepath.Join(base, "web"), "main", map[string]string{
		"package.json": `{"dependencies":{"react":"^19.0.0"}}`,
		"App.tsx":      "export const app = 1\n",
	})

	git := core.NewExecGitRunner()
	ctx := context.Background()
	_, _, _, _ = workspace.InitWorkspaceFile(wsMain, false)
	_, _ = workspace.EnsureGitignore(wsMain)
	_, err := workspace.AddRepo(ctx, git, wsMain, apiMain, workspace.AddRepoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = workspace.AddRepo(ctx, git, wsMain, webMain, workspace.AddRepoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, wsMain, "add", ".")
	_, _ = git.Run(ctx, wsMain, "commit", "-m", "setup ws")

	wsBase, _ := git.Run(ctx, wsMain, "rev-parse", "HEAD")
	wsWT := filepath.Join(base, "ws-feat")
	if _, err := git.Run(ctx, wsMain, "worktree", "add", "-b", "feature/demo", wsWT, wsBase); err != nil {
		t.Fatal(err)
	}
	if r, err := filepath.EvalSymlinks(wsWT); err == nil {
		wsWT = r
	}
	if _, err := workspace.PrepareReadonly(ctx, git, wsWT, nil); err != nil {
		t.Fatal(err)
	}

	wsCfg, err := workspace.LoadConfig(ctx, git, wsWT)
	if err != nil {
		t.Fatal(err)
	}
	orca := &stubOrca{worktreePath: wsWT, worktreeID: "wt-ws", branch: "feature/demo"}
	var out bytes.Buffer
	hctx := core.NewContext(wsWT, git, orca, workspace.NewWorkspaceRepoScope(wsWT, wsCfg), nil, core.DefaultGateConfig())
	hctx.Stdout = &out
	if err := plugins.RegisterAll(hctx, nil); err != nil {
		t.Fatal(err)
	}

	var dispatches []role.LaunchOptions
	dispatchStub := func(_ context.Context, _ *core.Context, opts role.LaunchOptions) (map[string]any, error) {
		dispatches = append(dispatches, opts)
		return map[string]any{"session": "s-1"}, nil
	}

	featDir := filepath.Join(wsWT, "docs/features/demo")
	_ = os.MkdirAll(featDir, 0o755)
	_ = os.WriteFile(filepath.Join(featDir, "analysis.md"), []byte("# Analysis\n- Базовый SHA всей фичи — "+wsBase+"\n"), 0o644)
	specDraft := "# Spec\n- Ревизия — 1\n- Состояние — черновик\n- Затронутые репозитории — api\n\n## Критерии приёмки\n- api обновлен\n"
	_ = os.WriteFile(filepath.Join(featDir, "spec.md"), []byte(specDraft), 0o644)

	// proposal & build
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "proposal"}); err != nil {
		t.Fatal(err)
	}
	var prop map[string]any
	_ = json.Unmarshal(bytes.TrimSpace(out.Bytes()), &prop)
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "build", Arg: prop["draft"].(string), DispatchFn: dispatchStub}); err != nil {
		t.Fatalf("build: %v", err)
	}
	tokBuild := dispatches[len(dispatches)-1].DispatchToken

	// Builder edits api only (web stays readonly) and writes implementation.md with fs-observation!
	apiWT := filepath.Join(wsWT, "repos", "api")
	_ = os.WriteFile(filepath.Join(apiWT, "api.go"), []byte("package api\nfunc Hello() string { return \"feature\" }\n"), 0o644)
	_, _ = git.Run(ctx, apiWT, "add", "api.go")
	_, _ = git.Run(ctx, apiWT, "commit", "-m", "feat api")
	apiEnd, _ := git.Run(ctx, apiWT, "rev-parse", "HEAD")

	writeImpl := func(sha string) {
		body := "# Impl\n- Ревизия spec.md — 1\n- Состояние — готова к ревью\n- Базовый SHA всей фичи — " + wsBase +
			"\n- Итоговый SHA кода — api:" + sha + "\n\n## Проверенные файлы и контракты\n- `api:api.go` — проверен контракт\n"
		_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(body), 0o644)
	}
	writeImpl(apiEnd)

	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tokBuild}); err != nil {
		t.Fatalf("builder done: %v", err)
	}

	// approve & reviewer accept
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "approve", Arg: "api:" + apiEnd, DispatchFn: dispatchStub}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	tokRev := dispatches[len(dispatches)-1].DispatchToken
	t.Run("mounted service uses workspace review permissions", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Error("connector sent a write request during workspace review")
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			fmt.Fprint(w, `{"state":"ok"}`)
		}))
		defer server.Close()
		home := t.TempDir()
		dir := filepath.Join(home, "connectors")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		config := `{"kind":"http","base_url":` + fmt.Sprintf("%q", server.URL) + `,
			"roles":["planner","reviewer"],"permissions":{"read":true,"write":true},
			"allow_actions":["get_status","update_status"],
			"actions":{"get_status":{"path":"/status"},"update_status":{"method":"POST","path":"/status"}}
		}`
		if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		service, err := ext.Open(ctx, apiWT, home)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Call(ctx, "status", "update_status", json.RawMessage("{}"), ""); err == nil ||
			!strings.Contains(err.Error(), "unavailable during review") {
			t.Fatalf("mounted service write must be denied by review policy, got %v", err)
		}
		if _, err := service.Call(ctx, "status", "get_status", json.RawMessage("{}"), ""); err != nil {
			t.Fatalf("reviewer read should remain available: %v", err)
		}
	})
	reviewBody := "# Review\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — " + wsBase + "\n- Итоговый SHA кода — api:" + apiEnd +
		"\n- Вердикт — принято\n\n## Spec\n- spec.md:7 — проверено → выполнено\n- Итог Spec — принято\n\n## Standards\n- Итог Standards — замечаний нет\n"
	_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte(reviewBody), 0o644)
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tokRev}); err != nil {
		t.Fatalf("reviewer done: %v", err)
	}
	_ = os.WriteFile(filepath.Join(featDir, "summary.md"), []byte("# Summary\nOK\n"), 0o644)

	// Introduce a conflicting commit on apiMain -> finish-plan must reject!
	_ = os.WriteFile(filepath.Join(apiMain, "api.go"), []byte("package api\nfunc Hello() string { return \"main-conflict\" }\n"), 0o644)
	_, _ = git.Run(ctx, apiMain, "add", "api.go")
	_, _ = git.Run(ctx, apiMain, "commit", "-m", "main change")

	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "finish-plan"}); err == nil || !strings.Contains(err.Error(), "конфликт") {
		t.Fatalf("expected conflict error from finish-plan, got %v", err)
	}

	// Run FLOW sync -> resolve conflict in apiWT -> done -> accepted without re-review!
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "sync", DispatchFn: dispatchStub}); err != nil {
		t.Fatalf("sync: %v", err)
	}
	tokSync := dispatches[len(dispatches)-1].DispatchToken
	_, _, _, _ = git.RunWithEnv(ctx, apiWT, nil, "", "merge", "main")
	_ = os.WriteFile(filepath.Join(apiWT, "api.go"), []byte("package api\nfunc Hello() string { return \"merged-both\" }\n"), 0o644)
	_, _ = git.Run(ctx, apiWT, "add", "api.go")
	_, _ = git.Run(ctx, apiWT, "commit", "-m", "merge main")
	apiSyncedEnd, _ := git.Run(ctx, apiWT, "rev-parse", "HEAD")
	writeImpl(apiSyncedEnd)
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "done", Arg: tokSync}); err != nil {
		t.Fatalf("sync done: %v", err)
	}

	remote := filepath.Join(base, "origin.git")
	var publicationURL string
	if pr {
		for _, args := range [][]string{{"init", "--bare", remote}, {"remote", "add", "origin", remote}, {"push", "origin", "main"}} {
			if _, err := git.Run(ctx, apiMain, args...); err != nil {
				t.Fatal(err)
			}
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v3/repos/org/api/pulls" || r.Header.Get("Authorization") != "Bearer workspace-test-token" {
				t.Error("unexpected workspace publication request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch r.Method {
			case http.MethodGet:
				fmt.Fprint(w, "[]")
			case http.MethodPost:
				fmt.Fprintf(w, `{"html_url":%q,"state":"open","head":{"ref":"fix/demo","repo":{"full_name":"org/api"}},"base":{"ref":"main","repo":{"full_name":"org/api"}}}`, "http://"+r.Host+"/org/api/pull/42")
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		}))
		defer server.Close()
		publicationURL = server.URL + "/org/api/pull/42"
		home := t.TempDir()
		t.Setenv("AGENT_FLOW_HOME", home)
		token := "workspace-test-token"
		if err := ext.UpdateSecret(home, "WORKSPACE_TOKEN", &token); err != nil {
			t.Fatal(err)
		}
		config := core.ConnectorConfig{
			Kind: "http", BaseURL: server.URL + "/api/v3", Publication: "github",
			Roles: []string{"planner"}, AllowActions: []string{"find_change_request", "create_change_request"},
			Permissions: &core.ConnectorPermissions{Read: true, Write: true},
			Auth:        &core.ConnectorAuth{Type: "bearer", Secret: "WORKSPACE_TOKEN"},
		}
		encoded, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		connectorDir := filepath.Join(home, "connectors")
		if err := os.Mkdir(connectorDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(connectorDir, "workspace_publish.json"), encoded, 0600); err != nil {
			t.Fatal(err)
		}
		hctx.Git = workspaceRemote{GitRunner: git, url: server.URL + "/org/api.git"}
		hctx.Config.Git = &core.GitConfig{FinishMode: "pr", PushPolicy: "feature-only", PR: &core.PRConfig{Connector: "workspace_publish"}}
		// PR mode must succeed even when MainPath checkouts are on another branch with dirty edits!
		if _, err := git.Run(ctx, apiMain, "checkout", "-b", "wip/local-work"); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(apiMain, "dirty-wip.txt"), []byte("wip\n"), 0o644)
		if _, err := git.Run(ctx, wsMain, "checkout", "-b", "wip/ws-local"); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(wsMain, "dirty-ws.txt"), []byte("wip\n"), 0o644)
	}
	// Now finish-plan + finish + cleanup succeed!
	out.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "finish-plan"}); err != nil {
		t.Fatalf("finish-plan after sync: %v", err)
	}
	var planOut map[string]any
	_ = json.Unmarshal(bytes.TrimSpace(out.Bytes()), &planOut)
	out.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "finish", Arg: planOut["fingerprint"].(string)}); err != nil {
		t.Fatalf("finish: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var mergedOut map[string]any
	_ = json.Unmarshal([]byte(lines[len(lines)-1]), &mergedOut)
	if pr {
		if mergedOut["pr_urls"].(map[string]any)["api"] != publicationURL {
			t.Fatal(mergedOut)
		}
		head, _ := git.Run(ctx, remote, "rev-parse", "refs/heads/fix/demo")
		if head != apiSyncedEnd {
			t.Fatal(head)
		}
		if _, err := git.Run(ctx, wsWT, "show", "HEAD:docs/features/demo/summary.md"); err != nil {
			t.Fatal(err)
		}
		if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "cleanup", Arg: mergedOut["source"].(string)}); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Run(ctx, apiMain, "rev-parse", "--verify", "refs/heads/fix/demo"); err != nil {
			t.Fatal(err)
		}
		return
	}
	mergedCommit := mergedOut["commit"].(string)

	// Verify apiMain got the merged code!
	apiBytes, _ := os.ReadFile(filepath.Join(apiMain, "api.go"))
	if !strings.Contains(string(apiBytes), "merged-both") {
		t.Fatalf("expected merged api code in apiMain, got %s", string(apiBytes))
	}

	if err := flow.Run(ctx, hctx, flow.Options{Slug: "demo", Action: "cleanup", Arg: mergedCommit}); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if !orca.removed {
		t.Fatalf("expected Orca worktree rm")
	}
}
