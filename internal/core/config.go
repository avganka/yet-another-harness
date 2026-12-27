package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ShellHookConfig describes one external project shell hook in .agent-flow.json.
type ShellHookConfig struct {
	Matcher string `json:"matcher,omitempty"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
	OnError string `json:"on_error,omitempty"` // "fail" (default) or "warn"
}

// RoleModelConfig specifies a preferred (agent, model, effort) entry for a role
// in Orca runtime (stored in .agent-flow.json under "role_models").
type RoleModelConfig struct {
	Agent  string `json:"agent"`
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

// GateConfig represents project-level harness configuration loaded from
// .agent-flow.json or docs/agent-workflow/config.json.
type GateConfig struct {
	RoutineChecks     []string                     `json:"routine_checks,omitempty"`
	TimeoutSeconds    int                          `json:"timeout_seconds,omitempty"`
	FreshBuilderOnFix string                       `json:"fresh_builder_on_fix,omitempty"` // "auto" | "always" | "never"
	FSObservation     string                       `json:"fs_observation,omitempty"`       // "workspace" | "always" | "off"
	Runtime           string                       `json:"runtime,omitempty"`              // "auto" | "orca" | "opencode" | "codex" | "claude" | "manual"
	RuntimeModels     map[string]string            `json:"runtime_models,omitempty"`       // optional per-role model override for CLI runtimes
	RoleModels        map[string][]RoleModelConfig `json:"role_models,omitempty"`          // optional per-role model priority override for Orca
	Hooks             map[string][]ShellHookConfig `json:"hooks,omitempty"`
	HasRoutineChecks  bool                         `json:"-"`
	HasTimeoutSeconds bool                         `json:"-"`
}

// DefaultGateConfig returns the default harness configuration.
func DefaultGateConfig() GateConfig {
	return GateConfig{
		TimeoutSeconds:    120,
		FreshBuilderOnFix: "auto",
		FSObservation:     "workspace",
		Runtime:           "auto",
	}
}

// LoadGateConfig reads .agent-flow.json or docs/agent-workflow/config.json if present.
func LoadGateConfig(root string) (GateConfig, error) {
	cfg := DefaultGateConfig()
	for _, rel := range []string{".agent-flow.json", filepath.Join("docs", "agent-workflow", "config.json")} {
		p := filepath.Join(root, rel)
		info, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return cfg, err
		}
		if info.IsDir() {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return cfg, err
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			return cfg, fmt.Errorf("Неверный формат %s: ожидается JSON-объект (%w).", rel, err)
		}
		if raw == nil {
			return cfg, fmt.Errorf("Неверный формат %s: ожидается JSON-объект.", rel)
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			return cfg, fmt.Errorf("Неверный формат %s: %w", rel, err)
		}
		if _, ok := raw["routine_checks"]; ok {
			cfg.HasRoutineChecks = true
		}
		if _, ok := raw["timeout_seconds"]; ok {
			cfg.HasTimeoutSeconds = true
		}
		if cfg.TimeoutSeconds <= 0 {
			cfg.TimeoutSeconds = 120
		}
		cfg.FreshBuilderOnFix = normalizePolicy(cfg.FreshBuilderOnFix, "auto", "auto", "always", "never")
		cfg.FSObservation = normalizePolicy(cfg.FSObservation, "workspace", "workspace", "always", "off")
		return cfg, nil
	}
	return cfg, nil
}

func normalizePolicy(val, def string, allowed ...string) string {
	v := strings.ToLower(strings.TrimSpace(val))
	if v == "" {
		return def
	}
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	return def
}
