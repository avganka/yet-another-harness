package agentrt

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"yah/internal/core"
)

// OpenCodeRuntime runs roles via the native `opencode run` CLI with pure git worktrees,
// native OpenCode session resume (`--session`), `--title`, `--file`, and `--auto`.
// Orca-exclusive features (multi-provider quota API, embedded browser) are not required.
type OpenCodeRuntime struct {
	gitWorktreeManager
	Bin  string
	Exec CommandExecFunc
}

func NewOpenCodeRuntime(git core.GitRunner) *OpenCodeRuntime {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	bin := strings.TrimSpace(os.Getenv("YAH_OPENCODE_BIN"))
	if bin == "" {
		bin = "opencode"
	}
	return &OpenCodeRuntime{
		gitWorktreeManager: gitWorktreeManager{git: git, runtimeName: "opencode"},
		Bin:                bin,
	}
}

func (r *OpenCodeRuntime) Name() string { return "opencode" }

func (r *OpenCodeRuntime) Capabilities() core.Capabilities {
	return core.Capabilities{
		InteractiveChats: false,
		QuotaSelection:   false,
		EmbeddedBrowser:  false,
		NativeResume:     true,
		HeadlessDispatch: true,
		ManagedWorktrees: false,
	}
}

func (r *OpenCodeRuntime) FindPlannerSession(_ context.Context, _, _ string) (string, error) {
	return "opencode-local", nil
}

func (r *OpenCodeRuntime) NotifyPlanner(ctx context.Context, root, slug, _, message string) error {
	return appendLocalEvent(ctx, r.git, root, slug, message, os.Stderr)
}

func (r *OpenCodeRuntime) DispatchRole(
	ctx context.Context,
	hctx *core.Context,
	req core.DispatchRequest,
	buildPrompt func(reuse bool) (string, error),
) (core.DispatchResult, error) {
	bin := r.Bin
	if r.Exec == nil {
		if _, err := exec.LookPath(bin); err != nil {
			return core.DispatchResult{}, fmt.Errorf("OpenCode CLI (%s) не найден в PATH.", bin)
		}
	}

	sessionKey := fmt.Sprintf("opencode:%s:%s", req.Role, req.Slug)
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

	args := []string{"run", "--format", "json", "--title", req.Title, "--file", promptFile}
	if reuse {
		args = append(args, "--session", prevSession)
	}
	model, effort := resolveRuntimeModel("opencode", hctx.Config, req.Role, req.Quick, "YAH_OPENCODE_MODEL")
	if model != "" {
		modelArg := model
		if effort != "" && !strings.Contains(modelArg, "#") {
			modelArg += "#" + effort
		}
		args = append(args, "--model", modelArg)
	}
	if req.Dispatched && os.Getenv("YAH_OPENCODE_AUTO") != "0" {
		args = append(args, "--auto")
	}
	args = append(args, fmt.Sprintf("Выполни инструкции роли %s из прикреплённого файла %s.", req.Role, promptFile))

	stdout, stderr, err := runAgentCommand(ctx, r.Exec, req.Worktree.Path, bin, args, "", req.StepTimeout, req.IdleTimeout)
	if err != nil {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = strings.TrimSpace(stdout)
		}
		return core.DispatchResult{}, fmt.Errorf("opencode run (%s) завершился с ошибкой: %w\n%s", req.Role, err, detail)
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
	attachDispatchUsage(ctx, r.git, req, "opencode", sid, model, parseOpenCodeUsage(stdout), &res)
	if prevSession != "" && !reuse {
		res.ArchivedID = prevSession
	}
	return res, nil
}

// OpenConversation launches the interactive OpenCode TUI with an initial prompt.
// Top-level `opencode` TUI does not accept `--model` (only `opencode run` does).
func (r *OpenCodeRuntime) OpenConversation(ctx context.Context, root string, _ core.GateConfig, _, prompt string) error {
	return runInteractiveCLI(ctx, root, r.Bin, "--prompt", prompt)
}

func (r *OpenCodeRuntime) OpenPreview(_ context.Context, _, url, _ string) (bool, string, string) {
	return openSystemBrowser(url)
}

func resolveRuntimeModel(agent string, cfg core.GateConfig, roleName string, quick bool, envVar string) (string, string) {
	var rawModel, rawEffort string
	if v := strings.TrimSpace(os.Getenv(envVar)); v != "" {
		rawModel = v
	} else if cfg.RuntimeModels != nil {
		keys := []string{roleName}
		if quick && roleName == "planner" {
			keys = []string{"planner_quick", "planner"}
		}
		for _, key := range keys {
			if rm, ok := cfg.RuntimeModels[key]; ok {
				m := strings.TrimSpace(rm.Model)
				e := strings.TrimSpace(rm.Effort)
				if m != "" || e != "" {
					rawModel, rawEffort = m, e
					break
				}
			}
		}
	}
	model, effort := core.NormalizeModelEffort(agent, rawModel, rawEffort)
	if model != "" && !core.ValidFlagValue(model) {
		model = ""
	}
	if effort != "" && !core.ValidFlagValue(effort) {
		effort = ""
	}
	return model, effort
}

func trimOutputTail(s string, maxChars int) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) <= maxChars {
		return trimmed
	}
	return trimmed[len(trimmed)-maxChars:]
}
