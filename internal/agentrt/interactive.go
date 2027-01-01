package agentrt

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"yah/internal/core"
)

// OpenConversation starts an interactive assistant in the current checkout.
// Unlike FLOW dispatch, it never resumes a feature session or auto-approves edits.
func OpenConversation(ctx context.Context, rt core.Runtime, root string, cfg core.GateConfig, title, prompt string) error {
	opener, ok := rt.(core.ConversationOpener)
	if !ok {
		return fmt.Errorf("Рантайм %s не поддерживает интерактивный чат", rt.Name())
	}
	return opener.OpenConversation(ctx, root, cfg, title, prompt)
}

func buildModelInteractiveArgs(agent string, cfg core.GateConfig, envVar, prompt string, withEffort bool) []string {
	var args []string
	if model, effort := resolveRuntimeModel(agent, cfg, "planner", false, envVar); model != "" {
		args = append(args, "--model", model)
		if withEffort && effort != "" {
			args = append(args, "--effort", effort)
		}
	}
	args = append(args, prompt)
	return args
}

func runModelInteractiveCLI(ctx context.Context, root, bin, agent string, cfg core.GateConfig, envVar, prompt string, withEffort bool) error {
	return runInteractiveCLI(ctx, root, bin, buildModelInteractiveArgs(agent, cfg, envVar, prompt, withEffort)...)
}

func runInteractiveCLI(ctx context.Context, root, bin string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = root
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
