package agentrt

import (
	"context"
	"fmt"
	"os"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

// ManualRuntime is the universal zero-dependency runtime that works inside ANY IDE,
// subagent environment, interactive OpenCode/Cursor/Windsurf session, or plain terminal.
// It uses pure `git worktree` and saves the assembled cache-friendly prompt to disk so
// the caller (human or host agent's subagent tool) can execute it directly.
type ManualRuntime struct {
	gitWorktreeManager
}

func NewManualRuntime(git core.GitRunner) *ManualRuntime {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	return &ManualRuntime{
		gitWorktreeManager: gitWorktreeManager{git: git, runtimeName: "manual"},
	}
}

func (r *ManualRuntime) Name() string { return "manual" }

func (r *ManualRuntime) Capabilities() core.Capabilities {
	return core.Capabilities{}
}

func (r *ManualRuntime) FindPlannerSession(_ context.Context, _, _ string) (string, error) {
	return "manual-local", nil
}

func (r *ManualRuntime) NotifyPlanner(ctx context.Context, root, slug, _, message string) error {
	return appendLocalEvent(ctx, r.git, root, slug, message, os.Stderr)
}

func (r *ManualRuntime) DispatchRole(
	ctx context.Context,
	_ *core.Context,
	req core.DispatchRequest,
	buildPrompt func(reuse bool) (string, error),
) (core.DispatchResult, error) {
	prompt, err := buildPrompt(false)
	if err != nil {
		return core.DispatchResult{}, err
	}
	promptFile, err := writePromptArtifact(ctx, r.git, req.Worktree.Path, req.Slug, req.Role, prompt)
	if err != nil {
		return core.DispatchResult{}, err
	}
	return core.DispatchResult{
		SessionID:  fmt.Sprintf("manual-%s-%s", req.Role, req.Slug),
		Reused:     false,
		Delivery:   "printed",
		PromptFile: promptFile,
	}, nil
}

// OpenConversation prints the ready-to-paste prompt for manual / external IDE chats.
func (r *ManualRuntime) OpenConversation(_ context.Context, root string, _ core.GateConfig, _, prompt string) error {
	fmt.Printf("В режиме manual откройте чат агента в папке %s и отправьте ему сообщение:\n%s\n", root, prompt)
	return nil
}

func (r *ManualRuntime) OpenPreview(_ context.Context, _, url, _ string) (bool, string, string) {
	return openSystemBrowser(url)
}
