package agentrt

import (
	"context"
	"fmt"
	"os"
	"strings"

	"yah/internal/core"
)

// CodexRuntime runs roles via `codex exec` / `codex exec resume` with pure git worktrees.
type CodexRuntime struct {
	gitWorktreeManager
	Bin  string
	Exec CommandExecFunc
}

func NewCodexRuntime(git core.GitRunner) *CodexRuntime {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	bin := strings.TrimSpace(os.Getenv("YAH_CODEX_BIN"))
	if bin == "" {
		bin = "codex"
	}
	return &CodexRuntime{
		gitWorktreeManager: gitWorktreeManager{git: git, runtimeName: "codex"},
		Bin:                bin,
		Exec:               defaultCommandExec,
	}
}

func (r *CodexRuntime) Name() string { return "codex" }

func (r *CodexRuntime) Capabilities() core.Capabilities {
	return core.Capabilities{
		InteractiveChats: false,
		QuotaSelection:   false,
		EmbeddedBrowser:  false,
		NativeResume:     true,
		HeadlessDispatch: true,
		ManagedWorktrees: false,
	}
}

func (r *CodexRuntime) FindPlannerSession(_ context.Context, _, _ string) (string, error) {
	return "codex-local", nil
}

func (r *CodexRuntime) NotifyPlanner(ctx context.Context, root, slug, _, message string) error {
	return appendLocalEvent(ctx, r.git, root, slug, message, os.Stderr)
}

func (r *CodexRuntime) DispatchRole(
	ctx context.Context,
	hctx *core.Context,
	req core.DispatchRequest,
	buildPrompt func(reuse bool) (string, error),
) (core.DispatchResult, error) {

	sessionKey := fmt.Sprintf("codex:%s:%s", req.Role, req.Slug)
	prevSession := loadCLISession(ctx, r.git, req.Worktree.Path, sessionKey)
	reuse := prevSession != "" && !req.Fresh && !req.Fallback

	prompt, err := buildPrompt(reuse)
	if err != nil {
		return core.DispatchResult{}, err
	}
	promptFile, err := writePromptArtifact(ctx, r.git, req.Worktree.Path, req.Slug, req.Role, prompt)
	if err != nil {
		return core.DispatchResult{}, err
	}

	model, effort := resolveRuntimeModel("codex", hctx.Config, req.Role, req.Quick, "YAH_CODEX_MODEL")
	var args []string
	if reuse {
		args = []string{"-c", "project_doc_max_bytes=0", "exec", "resume", "--json"}
		if model != "" {
			args = append(args, "--model", model)
		}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
		args = append(args, prevSession, "-")
	} else {
		args = []string{"-c", "project_doc_max_bytes=0", "exec", "--json"}
		if req.Dispatched && os.Getenv("YAH_CODEX_FULL_AUTO") != "0" {
			sandbox := strings.TrimSpace(os.Getenv("YAH_CODEX_SANDBOX"))
			if sandbox == "" {
				sandbox = "workspace-write"
			}
			args = append(args, "-s", sandbox)
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		if effort != "" {
			args = append(args, "--effort", effort)
		}
		args = append(args, "-")
	}

	stdout, stderr, err := runAgentCommand(ctx, r.Exec, req.Worktree.Path, r.Bin, args, prompt, req.StepTimeout, req.IdleTimeout)
	if err != nil {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = strings.TrimSpace(stdout)
		}
		return core.DispatchResult{}, fmt.Errorf("codex exec (%s) завершился с ошибкой: %w\n%s", req.Role, err, detail)
	}

	sid := extractJSONSessionID(stdout)
	if sid == "" {
		sid = prevSession
	}
	if sid != "" {
		saveCLISession(ctx, r.git, req.Worktree.Path, sessionKey, sid)
	}

	res := core.DispatchResult{
		SessionID:      sid,
		Reused:         reuse,
		RequestedModel: model,
		Delivery:       "completed",
		PromptFile:     promptFile,
		FreshContext:   prevSession != "" && !reuse && req.Fresh,
		Output:         trimOutputTail(stdout, 2000),
	}
	attachDispatchUsage(ctx, r.git, req, "codex", sid, model, parseCodexUsage(stdout), &res)
	if prevSession != "" && !reuse {
		res.ArchivedID = prevSession
	}
	return res, nil
}

func (r *CodexRuntime) OpenConversation(ctx context.Context, root string, cfg core.GateConfig, _, prompt string) error {
	// Top-level interactive `codex` supports `--model`, but not `--effort`.
	return runModelInteractiveCLI(ctx, root, r.Bin, "codex", cfg, "YAH_CODEX_MODEL", prompt, false)
}

func (r *CodexRuntime) OpenPreview(_ context.Context, _, url, _ string) (bool, string, string) {
	return openSystemBrowser(url)
}
