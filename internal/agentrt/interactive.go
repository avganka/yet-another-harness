package agentrt

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/alexkalmuk/ai-harness/internal/core"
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

func runModelInteractiveCLI(ctx context.Context, root, bin string, cfg core.GateConfig, envVar, prompt string) error {
	var args []string
	if model := resolveRuntimeModel(cfg, "planner", envVar); model != "" {
		args = append(args, "--model", model)
	}
	args = append(args, prompt)
	return runInteractiveCLI(ctx, root, bin, args...)
}

func runInteractiveCLI(ctx context.Context, root, bin string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = root
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
