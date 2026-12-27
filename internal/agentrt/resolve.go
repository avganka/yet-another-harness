package agentrt

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

// Resolve selects a core.Runtime using explicit flag -> AGENT_FLOW_RUNTIME env ->
// .agent-flow.json runtime -> automatic host detection.
func Resolve(ctx context.Context, git core.GitRunner, orca core.OrcaClient, root, requested, configRuntime string) (core.Runtime, error) {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	if orca == nil {
		orca = core.NewExecOrcaClient()
	}

	choice := strings.ToLower(strings.TrimSpace(requested))
	if choice == "" {
		choice = strings.ToLower(strings.TrimSpace(os.Getenv("AGENT_FLOW_RUNTIME")))
	}
	if choice == "" {
		choice = strings.ToLower(strings.TrimSpace(configRuntime))
	}
	if choice == "" || choice == "auto" {
		choice = detectRuntime(ctx, orca, root)
	}

	switch choice {
	case "orca":
		return NewOrcaRuntime(git, orca), nil
	case "opencode":
		return NewOpenCodeRuntime(git), nil
	case "codex":
		return NewCodexRuntime(git), nil
	case "claude":
		return NewClaudeRuntime(git), nil
	case "manual":
		return NewManualRuntime(git), nil
	default:
		return nil, fmt.Errorf("Неизвестный рантайм %q. Доступны: auto, orca, opencode, codex, claude, manual.", choice)
	}
}

func detectRuntime(ctx context.Context, orca core.OrcaClient, root string) string {
	// 1. Explicit host session markers take priority so running OpenCode/Claude/Codex
	// outside Orca never accidentally grabs a background Orca app.
	if os.Getenv("ORCA_TERMINAL_HANDLE") != "" || os.Getenv("ORCA_CLI_COMMAND") != "" {
		return "orca"
	}
	if os.Getenv("OPENCODE") != "" || os.Getenv("OPENCODE_CLIENT") != "" {
		return "opencode"
	}
	if os.Getenv("CLAUDECODE") != "" {
		return "claude"
	}
	if os.Getenv("CODEX_THREAD_ID") != "" || os.Getenv("CODEX_SANDBOX") != "" {
		return "codex"
	}

	// 2. If Orca CLI is available and knows this repository, use Orca for full capabilities.
	if root != "" && orca != nil {
		if _, err := orca.Executable(); err == nil {
			if _, err := orca.JSON(ctx, root, "worktree", "show", "--worktree", "path:"+root); err == nil {
				return "orca"
			}
		}
	}

	// 3. Fallback to installed headless agent CLIs, then universal manual mode.
	for _, cand := range []struct {
		name string
		bin  string
	}{
		{"opencode", "opencode"},
		{"codex", "codex"},
		{"claude", "claude"},
	} {
		if _, err := exec.LookPath(cand.bin); err == nil {
			return cand.name
		}
	}
	return "manual"
}

// RuntimeInfo describes one runtime adapter's availability and capabilities.
type RuntimeInfo struct {
	Name         string            `json:"name"`
	Available    bool              `json:"available"`
	Active       bool              `json:"active"`
	Capabilities core.Capabilities `json:"capabilities"`
}

// InspectRuntimes reports the active runtime and availability of all 5 adapters.
func InspectRuntimes(ctx context.Context, git core.GitRunner, orca core.OrcaClient, root, requested, configRuntime string) ([]RuntimeInfo, string, error) {
	active, err := Resolve(ctx, git, orca, root, requested, configRuntime)
	if err != nil {
		return nil, "", err
	}
	all := []core.Runtime{
		NewOrcaRuntime(git, orca),
		NewOpenCodeRuntime(git),
		NewCodexRuntime(git),
		NewClaudeRuntime(git),
		NewManualRuntime(git),
	}
	out := make([]RuntimeInfo, 0, len(all))
	for _, rt := range all {
		avail := false
		switch rt.Name() {
		case "orca":
			_, err := orca.Executable()
			avail = err == nil
		case "opencode":
			_, err := exec.LookPath("opencode")
			avail = err == nil
		case "codex":
			_, err := exec.LookPath("codex")
			avail = err == nil
		case "claude":
			_, err := exec.LookPath("claude")
			avail = err == nil
		case "manual":
			avail = true
		}
		out = append(out, RuntimeInfo{
			Name:         rt.Name(),
			Available:    avail,
			Active:       rt.Name() == active.Name(),
			Capabilities: rt.Capabilities(),
		})
	}
	return out, active.Name(), nil
}
