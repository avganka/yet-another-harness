package agentrt_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/agentrt"
	"yah/internal/core"
	"yah/internal/flow"
	"yah/internal/plugins"
	"yah/internal/role"
	"yah/internal/templates"
)

func initTestRepo(t *testing.T, dir string) (string, string, core.GitRunner) {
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
	_ = os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n"), 0o644)
	_, _ = git.Run(ctx, dir, "add", ".")
	_, _ = git.Run(ctx, dir, "commit", "-m", "init")
	sha, _ := git.Run(ctx, dir, "rev-parse", "HEAD")
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	return dir, sha, git
}

func TestResolveAutoDetectionByEnvironment(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()

	t.Setenv("YAH_RUNTIME", "")
	t.Setenv("ORCA_TERMINAL_HANDLE", "")
	t.Setenv("ORCA_CLI_COMMAND", "")
	t.Setenv("OPENCODE", "")
	t.Setenv("OPENCODE_CLIENT", "")
	t.Setenv("CLAUDECODE", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CODEX_SANDBOX", "")

	t.Run("explicit override wins", func(t *testing.T) {
		t.Setenv("ORCA_TERMINAL_HANDLE", "term-1")
		rt, err := agentrt.Resolve(ctx, git, nil, "", "opencode", "auto")
		if err != nil || rt.Name() != "opencode" {
			t.Fatalf("got %v (err=%v), want opencode", rt, err)
		}
	})

	t.Run("OPENCODE env selects opencode", func(t *testing.T) {
		t.Setenv("OPENCODE", "1")
		rt, err := agentrt.Resolve(ctx, git, nil, "", "", "auto")
		if err != nil || rt.Name() != "opencode" {
			t.Fatalf("got %v (err=%v), want opencode", rt, err)
		}
		caps := rt.Capabilities()
		if caps.QuotaSelection || caps.EmbeddedBrowser || !caps.HeadlessDispatch || !caps.NativeResume {
			t.Fatalf("unexpected opencode capabilities: %+v", caps)
		}
	})

	t.Run("CLAUDECODE env selects claude", func(t *testing.T) {
		t.Setenv("CLAUDECODE", "1")
		rt, err := agentrt.Resolve(ctx, git, nil, "", "", "auto")
		if err != nil || rt.Name() != "claude" {
			t.Fatalf("got %v (err=%v), want claude", rt, err)
		}
	})

	t.Run("ORCA_TERMINAL_HANDLE selects orca with exclusive capabilities", func(t *testing.T) {
		t.Setenv("ORCA_TERMINAL_HANDLE", "t-1")
		rt, err := agentrt.Resolve(ctx, git, nil, "", "", "auto")
		if err != nil || rt.Name() != "orca" {
			t.Fatalf("got %v (err=%v), want orca", rt, err)
		}
		caps := rt.Capabilities()
		if !caps.InteractiveChats || !caps.QuotaSelection || !caps.EmbeddedBrowser || !caps.ManagedWorktrees {
			t.Fatalf("expected Orca exclusive capabilities enabled, got %+v", caps)
		}
	})
}

func TestOpenCodeCodexClaudeDispatchAndSessionResume(t *testing.T) {
	base := t.TempDir()
	mainDir, _, git := initTestRepo(t, filepath.Join(base, "repo"))
	ctx := context.Background()

	// 1. OpenCode: create worktree via pure git worktree, dispatch fresh -> reuse -> fresh!
	oc := agentrt.NewOpenCodeRuntime(git)
	wt, err := oc.PrepareWorktree(ctx, core.WorktreeRequest{
		Repository: mainDir,
		Slug:       "csv-export",
	})
	if err != nil {
		t.Fatalf("OpenCode PrepareWorktree: %v", err)
	}
	if !wt.Created || wt.Branch != "feature/csv-export" {
		t.Fatalf("unexpected worktree: %+v", wt)
	}

	var calls [][]string
	oc.Exec = func(_ context.Context, _ string, _ string, args []string, _ string) (string, string, error) {
		calls = append(calls, append([]string(nil), args...))
		return `{"type":"step","sessionID":"oc-sess-1"}` + "\n", "", nil
	}

	cfg := core.DefaultGateConfig()
	cfg.RuntimeModels = map[string]core.RuntimeModelConfig{"builder": {Model: "opencode-go/glm-5.4", Effort: "high"}}
	hctx := core.NewContext(wt.Path, git, nil, core.NewSingleRepoScope(wt.Path, "main"), nil, cfg)
	hctx.Runtime = oc

	// First run: no --session, includes --auto, --model, --file
	res1, err := oc.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "csv-export", Worktree: wt, Title: "Builder · csv-export", Dispatched: true,
	}, func(reuse bool) (string, error) {
		if reuse {
			t.Fatalf("first run should not reuse")
		}
		return "FULL PROMPT", nil
	})
	if err != nil {
		t.Fatalf("opencode dispatch 1: %v", err)
	}
	if res1.SessionID != "oc-sess-1" || res1.Reused || res1.Delivery != "completed" {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	joined1 := strings.Join(calls[0], " ")
	if !strings.Contains(joined1, "--auto") || !strings.Contains(joined1, "--model opencode-go/glm-5.4#high") || strings.Contains(joined1, "--session") {
		t.Fatalf("unexpected opencode args 1: %s", joined1)
	}

	// Second run: reuses --session oc-sess-1!
	res2, err := oc.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "csv-export", Worktree: wt, Title: "Builder · csv-export", Dispatched: true,
	}, func(reuse bool) (string, error) {
		if !reuse {
			t.Fatalf("second run should reuse session")
		}
		return "DELTA PROMPT", nil
	})
	if err != nil {
		t.Fatalf("opencode dispatch 2: %v", err)
	}
	if !res2.Reused || !strings.Contains(strings.Join(calls[1], " "), "--session oc-sess-1") {
		t.Fatalf("expected --session oc-sess-1 on reuse, got %v", calls[1])
	}

	// Third run with Fresh=true: drops --session and starts clean!
	res3, err := oc.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "csv-export", Worktree: wt, Title: "Builder · csv-export", Dispatched: true, Fresh: true,
	}, func(reuse bool) (string, error) {
		if reuse {
			t.Fatalf("fresh run must not reuse")
		}
		return "FRESH PROMPT", nil
	})
	if err != nil {
		t.Fatalf("opencode dispatch 3: %v", err)
	}
	if res3.Reused || !res3.FreshContext || strings.Contains(strings.Join(calls[2], " "), "--session") {
		t.Fatalf("expected fresh opencode run without --session, got res=%+v args=%v", res3, calls[2])
	}

	// 2. Codex CLI adapter check (stdin prompt + resume).
	cx := agentrt.NewCodexRuntime(git)
	var cxArgs [][]string
	var cxStdins []string
	cx.Exec = func(_ context.Context, _ string, _ string, args []string, stdin string) (string, string, error) {
		cxArgs = append(cxArgs, args)
		cxStdins = append(cxStdins, stdin)
		return `{"thread_id":"cx-thread-9"}` + "\n", "", nil
	}
	if _, err := cx.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "reviewer", Slug: "csv-export", Worktree: wt, Title: "Reviewer · csv-export", Dispatched: true,
	}, func(bool) (string, error) { return "REVIEW PROMPT", nil }); err != nil {
		t.Fatalf("codex dispatch 1: %v", err)
	}
	if _, err := cx.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "reviewer", Slug: "csv-export", Worktree: wt, Title: "Reviewer · csv-export", Dispatched: true,
	}, func(bool) (string, error) { return "RECHECK PROMPT", nil }); err != nil {
		t.Fatalf("codex dispatch 2: %v", err)
	}
	if cxStdins[0] != "REVIEW PROMPT" || !strings.Contains(strings.Join(cxArgs[1], " "), "exec resume --json cx-thread-9 -") {
		t.Fatalf("unexpected codex invocation: args=%v", cxArgs)
	}
	for i, args := range cxArgs {
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "-c project_doc_max_bytes=0") {
			t.Fatalf("codex call %d missing -c project_doc_max_bytes=0: %v", i, args)
		}
	}

	// 3. Claude Code CLI adapter check (--permission-mode acceptEdits + --resume).
	cl := agentrt.NewClaudeRuntime(git)
	var clArgs [][]string
	cl.Exec = func(_ context.Context, _ string, _ string, args []string, _ string) (string, string, error) {
		clArgs = append(clArgs, args)
		return `{"session_id":"cl-42"}`, "", nil
	}
	if _, err := cl.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "csv-export", Worktree: wt, Title: "Builder · csv-export", Dispatched: true,
	}, func(bool) (string, error) { return "BUILD", nil }); err != nil {
		t.Fatalf("claude dispatch 1: %v", err)
	}
	if _, err := cl.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "csv-export", Worktree: wt, Title: "Builder · csv-export", Dispatched: true,
	}, func(bool) (string, error) { return "FIX", nil }); err != nil {
		t.Fatalf("claude dispatch 2: %v", err)
	}
	if !strings.Contains(strings.Join(clArgs[0], " "), "--permission-mode acceptEdits") ||
		!strings.Contains(strings.Join(clArgs[1], " "), "--resume cl-42") {
		t.Fatalf("unexpected claude args: %v", clArgs)
	}
}

func TestFullFlowEndToEndWithoutOrcaUsingManualRuntime(t *testing.T) {
	base := t.TempDir()
	mainDir, baseSHA, git := initTestRepo(t, filepath.Join(base, "standalone"))
	ctx := context.Background()

	// Create feature worktree purely via ManualRuntime (ZERO Orca!).
	rt := agentrt.NewManualRuntime(git)
	wt, err := rt.PrepareWorktree(ctx, core.WorktreeRequest{
		Repository: mainDir,
		Slug:       "no-orca",
	})
	if err != nil {
		t.Fatalf("PrepareWorktree: %v", err)
	}

	var out bytes.Buffer
	// Notice OrcaClient is explicitly nil — proving ZERO Orca calls anywhere!
	cfg := core.DefaultGateConfig()
	cfg.RoleModels = map[string][]core.RoleModelConfig{"reviewer": {{Agent: "claude", Model: "sonnet"}}}
	hctx := core.NewContext(wt.Path, git, nil, core.NewSingleRepoScope(wt.Path, "main"), nil, cfg)
	hctx.Orca = nil
	hctx.Runtime = rt
	hctx.Stdout = &out
	if err := plugins.RegisterAll(hctx, templates.ReadDoc); err != nil {
		t.Fatal(err)
	}

	featDir := filepath.Join(wt.Path, "docs/features/no-orca")
	_ = os.MkdirAll(featDir, 0o755)
	_ = os.WriteFile(filepath.Join(featDir, "analysis.md"), []byte("# Analysis\n- Базовый SHA всей фичи — "+baseSHA+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "spec.md"), []byte("# Spec\n- Ревизия — 1\n- Состояние — черновик\n\n## Критерии приёмки\n- работает без Orca\n"), 0o644)

	// 1. proposal
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "no-orca", Action: "proposal"}); err != nil {
		t.Fatalf("proposal: %v", err)
	}
	var prop map[string]any
	_ = json.Unmarshal(bytes.TrimSpace(out.Bytes()), &prop)

	// 2. build (uses real role.Launch -> ManualRuntime -> writes prompt file, no Orca!)
	out.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "no-orca", Action: "build", Arg: prop["draft"].(string)}); err != nil {
		t.Fatalf("build without Orca: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var launchPayload map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &launchPayload); err != nil {
		t.Fatalf("parse manual launch output: %v (%s)", err, out.String())
	}
	promptFile, _ := launchPayload["prompt_file"].(string)
	if promptFile == "" || launchPayload["runtime"] != "manual" || launchPayload["delivery"] != "printed" {
		t.Fatalf("unexpected manual launch payload: %v", launchPayload)
	}
	promptBytes, err := os.ReadFile(promptFile)
	if err != nil || !strings.Contains(string(promptBytes), "--runtime manual") {
		t.Fatalf("expected prompt file with --runtime manual callback, err=%v", err)
	}

	// Read token from state store and complete builder step.
	stPath, _ := hctx.Store.StatePath(ctx, wt.Path, "no-orca")
	st, _ := hctx.Store.Load(stPath)
	_ = os.WriteFile(filepath.Join(wt.Path, "app.go"), []byte("package app\nfunc Standalone() bool { return true }\n"), 0o644)
	_, _ = git.Run(ctx, wt.Path, "add", "app.go")
	_, _ = git.Run(ctx, wt.Path, "commit", "-m", "feat: standalone")
	endSHA, _ := git.Run(ctx, wt.Path, "rev-parse", "HEAD")
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(
		"# Impl\n- Ревизия spec.md — 1\n- Состояние — готова к ревью\n- Базовый SHA всей фичи — "+baseSHA+"\n- Итоговый SHA кода — "+endSHA+"\n",
	), 0o644)

	if err := flow.Run(ctx, hctx, flow.Options{Slug: "no-orca", Action: "done", Arg: st.Token}); err != nil {
		t.Fatalf("builder done without Orca: %v", err)
	}

	// 3. approve -> reviewer done(accepted) -> finish-plan -> finish -> cleanup (pure git worktree remove!)
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "no-orca", Action: "approve", Arg: endSHA}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	st, _ = hctx.Store.Load(stPath)
	_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte(
		"# Review\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — "+baseSHA+"\n- Итоговый SHA кода — "+endSHA+
			"\n- Вердикт — принято\n\n## Spec\n- spec.md:6 — проверено → выполнено\n- Итог Spec — принято\n\n## Standards\n- Итог Standards — замечаний нет\n",
	), 0o644)
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "no-orca", Action: "done", Arg: st.Token}); err != nil {
		t.Fatalf("reviewer done: %v", err)
	}
	_ = os.WriteFile(filepath.Join(featDir, "summary.md"), []byte("# Summary\nWorks without Orca!\n"), 0o644)

	out.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "no-orca", Action: "finish-plan"}); err != nil {
		t.Fatalf("finish-plan: %v", err)
	}
	var planOut map[string]any
	_ = json.Unmarshal(bytes.TrimSpace(out.Bytes()), &planOut)

	out.Reset()
	if err := flow.Run(ctx, hctx, flow.Options{Slug: "no-orca", Action: "finish", Arg: planOut["fingerprint"].(string)}); err != nil {
		t.Fatalf("finish: %v", err)
	}
	finishLines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var mergedOut map[string]any
	_ = json.Unmarshal([]byte(finishLines[len(finishLines)-1]), &mergedOut)
	mergedCommit := mergedOut["commit"].(string)

	if err := flow.Run(ctx, hctx, flow.Options{Slug: "no-orca", Action: "cleanup", Arg: mergedCommit}); err != nil {
		t.Fatalf("cleanup without Orca: %v", err)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Fatalf("expected git worktree %s to be deleted on cleanup", wt.Path)
	}
	appBytes, _ := os.ReadFile(filepath.Join(mainDir, "app.go"))
	if !strings.Contains(string(appBytes), "Standalone") {
		t.Fatalf("expected merged code in mainDir, got %s", string(appBytes))
	}
	_ = role.RoleTitle("builder", "no-orca")
}

func TestHeadlessRuntimeNestedFlowDoneDoesNotDeadlock(t *testing.T) {
	base := t.TempDir()
	mainDir, baseSHA, git := initTestRepo(t, filepath.Join(base, "headless"))
	ctx := context.Background()

	oc := agentrt.NewOpenCodeRuntime(git)
	wt, err := oc.PrepareWorktree(ctx, core.WorktreeRequest{Repository: mainDir, Slug: "no-deadlock"})
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	cfg := core.DefaultGateConfig()
	cfg.RoleModels = map[string][]core.RoleModelConfig{"reviewer": {{Agent: "claude", Model: "sonnet"}}}
	hctx := core.NewContext(wt.Path, git, nil, core.NewSingleRepoScope(wt.Path, "main"), nil, cfg)
	hctx.Orca = nil
	hctx.Runtime = oc
	hctx.Stdout = &out
	if err := plugins.RegisterAll(hctx, templates.ReadDoc); err != nil {
		t.Fatal(err)
	}

	featDir := filepath.Join(wt.Path, "docs/features/no-deadlock")
	_ = os.MkdirAll(featDir, 0o755)
	_ = os.WriteFile(filepath.Join(featDir, "analysis.md"), []byte("# Analysis\n- Базовый SHA всей фичи — "+baseSHA+"\n"), 0o644)
	specBytes := []byte("# Spec\n- Ревизия — 1\n- Состояние — черновик\n\n## Критерии приёмки\n- без дедлока\n")
	_ = os.WriteFile(filepath.Join(featDir, "spec.md"), specBytes, 0o644)

	// Simulate a synchronous headless OpenCode agent that commits code and runs `flow.Run(..., "done")`
	// INSIDE DispatchRole — this would deadlock forever if flow.Run held flock during dispatch!
	oc.Exec = func(c context.Context, dir string, _ string, _ []string, _ string) (string, string, error) {
		_ = os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\nfunc NoDeadlock() {}\n"), 0o644)
		_, _ = git.Run(c, dir, "add", "app.go")
		_, _ = git.Run(c, dir, "commit", "-m", "feat")
		endSHA, _ := git.Run(c, dir, "rev-parse", "HEAD")
		_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(
			"# Impl\n- Ревизия spec.md — 1\n- Состояние — готова к ревью\n- Базовый SHA всей фичи — "+baseSHA+"\n- Итоговый SHA кода — "+endSHA+"\n",
		), 0o644)
		stPath, _ := hctx.Store.StatePath(c, dir, "no-deadlock")
		st, _ := hctx.Store.Load(stPath)
		if err := flow.Run(c, hctx, flow.Options{Slug: "no-deadlock", Action: "done", Arg: st.Token}); err != nil {
			return "", err.Error(), err
		}
		return `{"sessionID":"oc-nd-1"}` + "\n", "", nil
	}

	if err := flow.Run(ctx, hctx, flow.Options{Slug: "no-deadlock", Action: "build", Arg: core.BytesDigest(specBytes)}); err != nil {
		t.Fatalf("headless build deadlocked or failed: %v", err)
	}
	stPath, _ := hctx.Store.StatePath(ctx, wt.Path, "no-deadlock")
	st, _ := hctx.Store.Load(stPath)
	if st.Stage != "ready" {
		t.Fatalf("expected stage=ready after synchronous headless build, got %q", st.Stage)
	}
}

func TestFetchedTicketBranch(t *testing.T) {
	dir := t.TempDir()
	main, base, git := initTestRepo(t, filepath.Join(dir, "source"))
	ctx := context.Background()
	clone := filepath.Join(dir, "clone")
	if _, err := git.Run(ctx, main, "clone", main, clone); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, main, "commit", "--allow-empty", "-m", "advance"); err != nil {
		t.Fatal(err)
	}
	tip, _ := git.Run(ctx, main, "rev-parse", "HEAD")
	rt := agentrt.NewManualRuntime(git)
	wt, err := rt.PrepareWorktree(ctx, core.WorktreeRequest{Repository: clone, Slug: "export", Ticket: "APP-7", BranchTemplate: "fix/{ticket}-{slug}", FetchBeforeBranch: true})
	if err != nil {
		t.Fatal(err)
	}
	local, _ := git.Run(ctx, clone, "rev-parse", "HEAD")
	if wt.Branch != "fix/APP-7-export" || wt.Head != tip || local != base || tip == base {
		t.Fatalf("%+v %s", wt, local)
	}
}

func TestCodexRuntimeDispatchRoleSandboxFlags(t *testing.T) {
	base := t.TempDir()
	_, _, git := initTestRepo(t, filepath.Join(base, "codex-repo"))
	ctx := context.Background()
	rt := agentrt.NewManualRuntime(git)
	wt, err := rt.PrepareWorktree(ctx, core.WorktreeRequest{Repository: base + "/codex-repo", Slug: "cx-flags"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := core.DefaultGateConfig()
	cfg.RoleModels = map[string][]core.RoleModelConfig{"reviewer": {{Agent: "claude", Model: "sonnet"}}}
	hctx := core.NewContext(wt.Path, git, nil, core.NewSingleRepoScope(wt.Path, "main"), nil, cfg)

	var calls [][]string
	cx := agentrt.NewCodexRuntime(git)
	cx.Exec = func(_ context.Context, _ string, _ string, args []string, _ string) (string, string, error) {
		calls = append(calls, args)
		return `{"thread_id":"t-1"}` + "\n", "", nil
	}

	// Default: both builder and reviewer get -s workspace-write, never --full-auto or -s read-only.
	for _, role := range []string{"builder", "reviewer"} {
		if _, err := cx.DispatchRole(ctx, hctx, core.DispatchRequest{
			Role: role, Slug: "cx-flags", Worktree: wt, Dispatched: true, Fresh: true,
		}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
			t.Fatalf("dispatch %s: %v", role, err)
		}
	}
	for i, role := range []string{"builder", "reviewer"} {
		joined := strings.Join(calls[i], " ")
		if strings.Contains(joined, "--full-auto") || strings.Contains(joined, "-s read-only") {
			t.Fatalf("role %s must not use --full-auto or -s read-only: %v", role, calls[i])
		}
		if !strings.Contains(joined, "-s workspace-write") {
			t.Fatalf("role %s must use -s workspace-write: %v", role, calls[i])
		}
	}

	// YAH_CODEX_SANDBOX override.
	t.Setenv("YAH_CODEX_SANDBOX", "danger-full-access")
	if _, err := cx.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "cx-flags", Worktree: wt, Dispatched: true, Fresh: true,
	}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(calls[2], " "), "-s danger-full-access") {
		t.Fatalf("expected YAH_CODEX_SANDBOX override, got %v", calls[2])
	}

	// YAH_CODEX_FULL_AUTO=0 disables -s flag.
	t.Setenv("YAH_CODEX_FULL_AUTO", "0")
	if _, err := cx.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "cx-flags", Worktree: wt, Dispatched: true, Fresh: true,
	}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(calls[3], " "), " -s ") {
		t.Fatalf("expected no -s flag when YAH_CODEX_FULL_AUTO=0, got %v", calls[3])
	}
}

type fakeOrcaClient struct {
	handler func(args []string) (map[string]any, error)
}

func (f *fakeOrcaClient) Executable() (string, error) { return "/fake/orca", nil }
func (f *fakeOrcaClient) JSON(_ context.Context, _ string, args ...string) (map[string]any, error) {
	return f.handler(args)
}

func TestVersionedPromptArtifactsAcrossRuntimes(t *testing.T) {
	base := t.TempDir()
	mainDir, _, git := initTestRepo(t, filepath.Join(base, "repo"))
	ctx := context.Background()

	man := agentrt.NewManualRuntime(git)
	wt, err := man.PrepareWorktree(ctx, core.WorktreeRequest{Repository: mainDir, Slug: "ver-prompts"})
	if err != nil {
		t.Fatal(err)
	}
	gitDir, err := git.Run(ctx, wt.Path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		t.Fatal(err)
	}
	cfg := core.DefaultGateConfig()
	cfg.RoleModels = map[string][]core.RoleModelConfig{"reviewer": {{Agent: "claude", Model: "sonnet"}}}
	hctx := core.NewContext(wt.Path, git, nil, core.NewSingleRepoScope(wt.Path, "main"), nil, cfg)

	// 1. ManualRuntime saves r1 then r2 without overwriting r1.
	res1, err := man.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "ver-prompts", Worktree: wt,
	}, func(bool) (string, error) { return "MANUAL ROUND 1", nil })
	if err != nil {
		t.Fatal(err)
	}
	res2, err := man.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "ver-prompts", Worktree: wt,
	}, func(bool) (string, error) {
		// r1 must already exist on disk when r2 prompt is built.
		if _, statErr := os.Stat(filepath.Join(gitDir, "yah-ver-prompts-builder-r1-prompt.md")); statErr != nil {
			t.Fatalf("expected r1 prompt to exist before r2: %v", statErr)
		}
		return "MANUAL ROUND 2", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(res1.PromptFile) != "yah-ver-prompts-builder-r1-prompt.md" {
		t.Fatalf("expected r1 prompt file, got %q", res1.PromptFile)
	}
	if filepath.Base(res2.PromptFile) != "yah-ver-prompts-builder-r2-prompt.md" {
		t.Fatalf("expected r2 prompt file, got %q", res2.PromptFile)
	}
	b1, _ := os.ReadFile(res1.PromptFile)
	b2, _ := os.ReadFile(res2.PromptFile)
	if string(b1) != "MANUAL ROUND 1" || string(b2) != "MANUAL ROUND 2" {
		t.Fatalf("prompt contents mismatch: r1=%q r2=%q", string(b1), string(b2))
	}

	// 2. OpenCodeRuntime continues numbering to r3.
	oc := agentrt.NewOpenCodeRuntime(git)
	oc.Exec = func(_ context.Context, _ string, _ string, _ []string, _ string) (string, string, error) {
		return `{"type":"step","sessionID":"oc-1"}` + "\n", "", nil
	}
	res3, err := oc.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "ver-prompts", Worktree: wt, Dispatched: true,
	}, func(bool) (string, error) { return "OPENCODE ROUND 3", nil })
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(res3.PromptFile) != "yah-ver-prompts-builder-r3-prompt.md" {
		t.Fatalf("expected r3 prompt file, got %q", res3.PromptFile)
	}

	// 3. OrcaRuntime saves r1 (launch) and r2 (reuse) for reviewer without overwriting.
	var launched bool
	orca := agentrt.NewOrcaRuntime(git, &fakeOrcaClient{
		handler: func(args []string) (map[string]any, error) {
			switch {
			case len(args) >= 2 && args[0] == "agent" && args[1] == "list":
				if !launched {
					return map[string]any{"agents": []any{}}, nil
				}
				return map[string]any{"agents": []any{
					map[string]any{
						"kind":          "chat",
						"orcaSessionId": "orca-sess-1",
						"title":         "Reviewer · ver-prompts",
						"agent":         "claude",
						"model":         "sonnet",
					},
				}}, nil
			case len(args) >= 2 && args[0] == "host" && args[1] == "status":
				return map[string]any{"agents": []any{map[string]any{"name": "claude", "installed": true}}}, nil
			case len(args) >= 2 && args[0] == "agent" && args[1] == "launch":
				launched = true
				return map[string]any{
					"outcome": map[string]any{
						"kind":      "structured",
						"sessionId": "orca-sess-1",
					},
				}, nil
			case len(args) >= 2 && args[0] == "agent" && args[1] == "send":
				return map[string]any{"ok": true}, nil
			default:
				return map[string]any{}, nil
			}
		},
	})
	orcaRes1, err := orca.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "reviewer", Slug: "ver-prompts", Worktree: wt, Title: "Reviewer · ver-prompts",
	}, func(bool) (string, error) { return "ORCA ROUND 1", nil })
	if err != nil {
		t.Fatalf("orca launch: %v", err)
	}
	if filepath.Base(orcaRes1.PromptFile) != "yah-ver-prompts-reviewer-r1-prompt.md" {
		t.Fatalf("expected orca r1 prompt file, got %q", orcaRes1.PromptFile)
	}
	orcaRes2, err := orca.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "reviewer", Slug: "ver-prompts", Worktree: wt, Title: "Reviewer · ver-prompts",
	}, func(bool) (string, error) { return "ORCA ROUND 2", nil })
	if err != nil {
		t.Fatalf("orca send: %v", err)
	}
	if filepath.Base(orcaRes2.PromptFile) != "yah-ver-prompts-reviewer-r2-prompt.md" {
		t.Fatalf("expected orca r2 prompt file, got %q", orcaRes2.PromptFile)
	}
	ob1, _ := os.ReadFile(orcaRes1.PromptFile)
	ob2, _ := os.ReadFile(orcaRes2.PromptFile)
	if string(ob1) != "ORCA ROUND 1" || string(ob2) != "ORCA ROUND 2" {
		t.Fatalf("orca prompt contents mismatch: r1=%q r2=%q", string(ob1), string(ob2))
	}
}

func TestRuntimeEffortPropagationAndEnvOverride(t *testing.T) {
	ctx := context.Background()
	mainDir, _, git := initTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	wt := core.WorktreeInfo{Path: mainDir}

	cfg := core.DefaultGateConfig()
	cfg.RuntimeModels = map[string]core.RuntimeModelConfig{
		"builder": {Model: "gpt-6.3-astra", Effort: "high"},
		"planner": {Model: "claude-opus", Effort: "xhigh"},
	}

	// CodexRuntime passes --model and --effort in exec & exec resume.
	var codexCalls [][]string
	cx := agentrt.NewCodexRuntime(git)
	cx.Exec = func(_ context.Context, _, _ string, args []string, _ string) (string, string, error) {
		codexCalls = append(codexCalls, append([]string(nil), args...))
		return `{"thread_id":"cx-1"}` + "\n", "", nil
	}
	hctx := core.NewContext(mainDir, git, nil, core.NewSingleRepoScope(mainDir, "main"), nil, cfg)
	if _, err := cx.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "effort-test", Worktree: wt, Title: "Builder",
	}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
		t.Fatalf("codex exec: %v", err)
	}
	if _, err := cx.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "effort-test", Worktree: wt, Title: "Builder",
	}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
		t.Fatalf("codex resume: %v", err)
	}
	for i, call := range codexCalls {
		joined := strings.Join(call, " ")
		if !strings.Contains(joined, "--model gpt-6.3-astra") || !strings.Contains(joined, "--effort high") {
			t.Fatalf("codex call %d missing --model/--effort: %s", i, joined)
		}
	}

	// ClaudeRuntime passes --model and --effort in -p.
	var claudeArgs []string
	cl := agentrt.NewClaudeRuntime(git)
	cl.Exec = func(_ context.Context, _, _ string, args []string, _ string) (string, string, error) {
		claudeArgs = append([]string(nil), args...)
		return `{"session_id":"cl-1","result":"ok"}`, "", nil
	}
	if _, err := cl.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "planner", Slug: "effort-test", Worktree: wt, Title: "Planner",
	}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
		t.Fatalf("claude -p: %v", err)
	}
	if joined := strings.Join(claudeArgs, " "); !strings.Contains(joined, "--model claude-opus") || !strings.Contains(joined, "--effort xhigh") {
		t.Fatalf("claude -p missing --model/--effort: %s", joined)
	}

	// Env override must NOT leak effort from .yah.json.
	t.Setenv("YAH_CODEX_MODEL", "gpt-5-mini")
	codexCalls = nil
	if _, err := cx.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "builder", Slug: "effort-test", Worktree: wt, Title: "Builder", Fresh: true,
	}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
		t.Fatalf("codex env override: %v", err)
	}
	if joined := strings.Join(codexCalls[0], " "); !strings.Contains(joined, "--model gpt-5-mini") || strings.Contains(joined, "--effort") {
		t.Fatalf("env override leaked effort from .yah.json: %s", joined)
	}
}

func TestPlannerQuickRouting(t *testing.T) {
	ctx := t.Context()
	mainDir, _, git := initTestRepo(t, filepath.Join(t.TempDir(), "repo"))
	wt := core.WorktreeInfo{Path: mainDir}

	cfg := core.DefaultGateConfig()
	cfg.RuntimeModels = map[string]core.RuntimeModelConfig{
		"planner":       {Model: "claude-opus", Effort: "xhigh"},
		"planner_quick": {Model: "claude-sonnet", Effort: "medium"},
	}

	// OpenCodeRuntime uses planner_quick when Quick=true and planner when Quick=false.
	var ocArgs [][]string
	oc := agentrt.NewOpenCodeRuntime(git)
	oc.Exec = func(_ context.Context, _, _ string, args []string, _ string) (string, string, error) {
		ocArgs = append(ocArgs, append([]string(nil), args...))
		return `{"sessionID":"oc-1"}`, "", nil
	}
	hctx := core.NewContext(mainDir, git, nil, core.NewSingleRepoScope(mainDir, "main"), nil, cfg)
	if _, err := oc.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "planner", Slug: "q-test", Worktree: wt, Title: "Planner", Quick: true, Fresh: true,
	}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
		t.Fatalf("opencode quick: %v", err)
	}
	if _, err := oc.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "planner", Slug: "q-test", Worktree: wt, Title: "Planner", Quick: false, Fresh: true,
	}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
		t.Fatalf("opencode normal: %v", err)
	}
	if joined := strings.Join(ocArgs[0], " "); !strings.Contains(joined, "--model claude-sonnet#medium") {
		t.Fatalf("opencode quick expected claude-sonnet#medium, got %s", joined)
	}
	if joined := strings.Join(ocArgs[1], " "); !strings.Contains(joined, "--model claude-opus#xhigh") {
		t.Fatalf("opencode normal expected claude-opus#xhigh, got %s", joined)
	}

	// CodexRuntime and ClaudeRuntime fall back to planner when planner_quick is absent.
	cfgNoQuick := core.DefaultGateConfig()
	cfgNoQuick.RuntimeModels = map[string]core.RuntimeModelConfig{
		"planner": {Model: "gpt-5", Effort: "high"},
	}
	hctxNoQuick := core.NewContext(mainDir, git, nil, core.NewSingleRepoScope(mainDir, "main"), nil, cfgNoQuick)
	var codexArgs []string
	cx := agentrt.NewCodexRuntime(git)
	cx.Exec = func(_ context.Context, _, _ string, args []string, _ string) (string, string, error) {
		codexArgs = append([]string(nil), args...)
		return `{"thread_id":"cx-q"}` + "\n", "", nil
	}
	if _, err := cx.DispatchRole(ctx, hctxNoQuick, core.DispatchRequest{
		Role: "planner", Slug: "q-test", Worktree: wt, Title: "Planner", Quick: true,
	}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
		t.Fatalf("codex quick fallback: %v", err)
	}
	if joined := strings.Join(codexArgs, " "); !strings.Contains(joined, "--model gpt-5") || !strings.Contains(joined, "--effort high") {
		t.Fatalf("codex quick fallback expected gpt-5/high, got %s", joined)
	}

	// Env var takes precedence over planner_quick.
	t.Setenv("YAH_CLAUDE_MODEL", "claude-haiku")
	var claudeArgs []string
	cl := agentrt.NewClaudeRuntime(git)
	cl.Exec = func(_ context.Context, _, _ string, args []string, _ string) (string, string, error) {
		claudeArgs = append([]string(nil), args...)
		return `{"session_id":"cl-q","result":"ok"}`, "", nil
	}
	if _, err := cl.DispatchRole(ctx, hctx, core.DispatchRequest{
		Role: "planner", Slug: "q-test", Worktree: wt, Title: "Planner", Quick: true,
	}, func(bool) (string, error) { return "PROMPT", nil }); err != nil {
		t.Fatalf("claude env override: %v", err)
	}
	if joined := strings.Join(claudeArgs, " "); !strings.Contains(joined, "--model claude-haiku") {
		t.Fatalf("claude env override expected claude-haiku, got %s", joined)
	}
}
