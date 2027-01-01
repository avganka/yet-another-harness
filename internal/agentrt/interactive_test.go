package agentrt

import (
	"strings"
	"testing"

	"yah/internal/core"
)

func TestBuildModelInteractiveArgs(t *testing.T) {
	cfg := core.DefaultGateConfig()
	cfg.RuntimeModels = map[string]core.RuntimeModelConfig{
		"planner": {Model: "claude-opus", Effort: "xhigh"},
	}
	codexArgs := strings.Join(buildModelInteractiveArgs("codex", cfg, "YAH_CODEX_MODEL", "hi", false), " ")
	if strings.Contains(codexArgs, "--effort") || !strings.Contains(codexArgs, "--model claude-opus") {
		t.Fatalf("interactive codex must pass --model without --effort, got: %s", codexArgs)
	}
	claudeArgs := strings.Join(buildModelInteractiveArgs("claude", cfg, "YAH_CLAUDE_MODEL", "hi", true), " ")
	if !strings.Contains(claudeArgs, "--model claude-opus") || !strings.Contains(claudeArgs, "--effort xhigh") {
		t.Fatalf("interactive claude must pass --model and --effort, got: %s", claudeArgs)
	}
}
