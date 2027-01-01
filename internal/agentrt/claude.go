package agentrt

import (
	"context"
	"fmt"
	"os"
	"strings"

	"yah/internal/core"
)

// ClaudeRuntime runs roles via `claude -p` (Claude Code CLI headless mode)
// with pure git worktrees and native `--resume` support.
type ClaudeRuntime struct {
	gitWorktreeManager
	Bin  string
	Exec CommandExecFunc
}

func NewClaudeRuntime(git core.GitRunner) *ClaudeRuntime {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	bin := strings.TrimSpace(os.Getenv("YAH_CLAUDE_BIN"))
	if bin == "" {
		bin = "claude"
	}
	return &ClaudeRuntime{
		gitWorktreeManager: gitWorktreeManager{git: git, runtimeName: "claude"},
		Bin:                bin,
		Exec:               defaultCommandExec,
	}
}

func (r *ClaudeRuntime) Name() string { return "claude" }

func (r *ClaudeRuntime) Capabilities() core.Capabilities {
	return core.Capabilities{
		InteractiveChats: false,
		QuotaSelection:   false,
		EmbeddedBrowser:  false,
		NativeResume:     true,
		HeadlessDispatch: true,
		ManagedWorktrees: false,
	}
}

func (r *ClaudeRuntime) FindPlannerSession(_ context.Context, _, _ string) (string, error) {
	return "claude-local", nil
}

func (r *ClaudeRuntime) NotifyPlanner(ctx context.Context, root, slug, _, message string) error {
	return appendLocalEvent(ctx, r.git, root, slug, message, os.Stderr)
}

func (r *ClaudeRuntime) DispatchRole(
	ctx context.Context,
	hctx *core.Context,
	req core.DispatchRequest,
	buildPrompt func(reuse bool) (string, error),
) (core.DispatchResult, error) {

	sessionKey := fmt.Sprintf("claude:%s:%s", req.Role, req.Slug)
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

	args := []string{"-p", "--output-format", "json"}
	if reuse {
		args = append(args, "--resume", prevSession)
	}
	model, effort := resolveRuntimeModel("claude", hctx.Config, req.Role, req.Quick, "YAH_CLAUDE_MODEL")
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	if req.Dispatched {
		permMode := strings.TrimSpace(os.Getenv("YAH_CLAUDE_PERMISSION_MODE"))
		if permMode == "" {
			permMode = "acceptEdits"
		}
		args = append(args, "--permission-mode", permMode)
	}

	stdout, stderr, err := runAgentCommand(ctx, r.Exec, req.Worktree.Path, r.Bin, args, prompt, req.StepTimeout, req.IdleTimeout)
	if err != nil {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = strings.TrimSpace(stdout)
		}
		return core.DispatchResult{}, fmt.Errorf("claude -p (%s) завершился с ошибкой: %w\n%s", req.Role, err, detail)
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
	attachDispatchUsage(ctx, r.git, req, "claude", sid, model, parseClaudeUsage(stdout), &res)
	if prevSession != "" && !reuse {
		res.ArchivedID = prevSession
	}
	return res, nil
}

func (r *ClaudeRuntime) OpenConversation(ctx context.Context, root string, cfg core.GateConfig, _, prompt string) error {
	return runModelInteractiveCLI(ctx, root, r.Bin, "claude", cfg, "YAH_CLAUDE_MODEL", prompt, true)
}

func (r *ClaudeRuntime) OpenPreview(_ context.Context, _, url, _ string) (bool, string, string) {
	return openSystemBrowser(url)
}
