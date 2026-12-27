package agentrt

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

// DiscoveredModel describes one live model discovered from an installed host/CLI.
type DiscoveredModel struct {
	Agent         string   `json:"agent"`
	ID            string   `json:"id"`
	Label         string   `json:"label,omitempty"`
	Description   string   `json:"description,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	IsDefault     bool     `json:"is_default,omitempty"`
	Source        string   `json:"source"` // "orca" | "opencode" | "fallback"
}

// DisplayName formats a concise human-readable line for interactive selection.
func (m DiscoveredModel) DisplayName() string {
	base := m.ID
	if m.Agent != "" && m.Source == "orca" {
		base = m.Agent + "/" + m.ID
	}
	if m.Label != "" && !strings.EqualFold(m.Label, m.ID) {
		return base + " (" + m.Label + ")"
	}
	return base
}

// DiscoverModels queries live model lists from Orca (`orca agent models --json`)
// and/or OpenCode CLI (`opencode models`), filtered appropriately for runtimeName.
func DiscoverModels(ctx context.Context, orca core.OrcaClient, runtimeName string) ([]DiscoveredModel, string) {
	rt := strings.ToLower(strings.TrimSpace(runtimeName))
	if rt == "" {
		rt = "auto"
	}

	var models []DiscoveredModel
	source := ""

	switch rt {
	case "opencode":
		if list := discoverOpenCodeModels(ctx); len(list) > 0 {
			return list, "opencode models"
		}
		if list := filterByAgent(discoverOrcaModels(ctx, orca), "opencode"); len(list) > 0 {
			return list, "orca agent models"
		}
		return fallbackModelsForRuntime("opencode"), "defaults"

	case "codex":
		if list := filterByAgent(discoverOrcaModels(ctx, orca), "codex"); len(list) > 0 {
			return list, "orca agent models"
		}
		return fallbackModelsForRuntime("codex"), "defaults"

	case "claude":
		if list := filterByAgent(discoverOrcaModels(ctx, orca), "claude"); len(list) > 0 {
			return list, "orca agent models"
		}
		return fallbackModelsForRuntime("claude"), "defaults"

	case "manual":
		return nil, "manual"

	default: // "orca" or "auto"
		if list := discoverOrcaModels(ctx, orca); len(list) > 0 {
			models = list
			source = "orca agent models"
		} else if list := discoverOpenCodeModels(ctx); len(list) > 0 {
			models = list
			source = "opencode models"
		} else {
			models = fallbackModelsForRuntime("orca")
			source = "defaults"
		}
		return models, source
	}
}

func discoverOrcaModels(ctx context.Context, orca core.OrcaClient) []DiscoveredModel {
	if orca == nil {
		orca = core.NewExecOrcaClient()
	}
	exe, err := orca.Executable()
	if err != nil {
		return nil
	}
	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, exe, "agent", "models", "--environment", "local", "--json")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil
	}
	return ParseOrcaModelsJSON(out.Bytes())
}

// ParseOrcaModelsJSON parses the JSON output of `orca agent models --json`.
func ParseOrcaModelsJSON(data []byte) []DiscoveredModel {
	var envelope struct {
		OK     bool `json:"ok"`
		Result []struct {
			Agent  string `json:"agent"`
			Models []struct {
				ID            string `json:"id"`
				Label         string `json:"label"`
				Description   string `json:"description"`
				IsDefault     bool   `json:"isDefault"`
				DefaultEffort string `json:"defaultEffort"`
				Efforts       []struct {
					Value string `json:"value"`
				} `json:"efforts"`
			} `json:"models"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || !envelope.OK {
		return nil
	}
	var out []DiscoveredModel
	for _, group := range envelope.Result {
		for _, m := range group.Models {
			if m.ID == "" {
				continue
			}
			efforts := make([]string, 0, len(m.Efforts))
			for _, e := range m.Efforts {
				if e.Value != "" {
					efforts = append(efforts, e.Value)
				}
			}
			out = append(out, DiscoveredModel{
				Agent:         group.Agent,
				ID:            m.ID,
				Label:         m.Label,
				Description:   m.Description,
				Efforts:       efforts,
				DefaultEffort: m.DefaultEffort,
				IsDefault:     m.IsDefault,
				Source:        "orca",
			})
		}
	}
	return out
}

func discoverOpenCodeModels(ctx context.Context) []DiscoveredModel {
	bin, err := exec.LookPath("opencode")
	if err != nil {
		return nil
	}
	runCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, "models")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil
	}
	return ParseOpenCodeModelsText(out.String())
}

// ParseOpenCodeModelsText parses newline-separated provider/model IDs from `opencode models`.
func ParseOpenCodeModelsText(raw string) []DiscoveredModel {
	var out []DiscoveredModel
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		id := strings.TrimSpace(line)
		if id == "" || strings.Contains(id, " ") || !strings.Contains(id, "/") {
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, DiscoveredModel{
			Agent:  "opencode",
			ID:     id,
			Source: "opencode",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func filterByAgent(list []DiscoveredModel, agent string) []DiscoveredModel {
	var out []DiscoveredModel
	for _, m := range list {
		if strings.EqualFold(m.Agent, agent) {
			out = append(out, m)
		}
	}
	return out
}

func fallbackModelsForRuntime(rt string) []DiscoveredModel {
	switch rt {
	case "opencode":
		return []DiscoveredModel{
			{Agent: "opencode", ID: "opencode-go/glm-5.4", Source: "fallback"},
			{Agent: "opencode", ID: "opencode-go/claude-haiku-5-5", Source: "fallback"},
			{Agent: "opencode", ID: "opencode-go/deepseek-v4-pro", Source: "fallback"},
			{Agent: "opencode", ID: "opencode-go/kimi-k3.1-pro", Source: "fallback"},
		}
	case "codex":
		return []DiscoveredModel{
			{Agent: "codex", ID: "gpt-6.3-astra", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium", Source: "fallback"},
			{Agent: "codex", ID: "gpt-6.2-sol", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium", Source: "fallback"},
		}
	case "claude":
		return []DiscoveredModel{
			{Agent: "claude", ID: "sonnet", Label: "Claude Sonnet", Source: "fallback"},
			{Agent: "claude", ID: "opus", Label: "Claude Opus", Source: "fallback"},
			{Agent: "claude", ID: "haiku", Label: "Claude Haiku", Source: "fallback"},
		}
	default:
		return []DiscoveredModel{
			{Agent: "antigravity", ID: "gemini-4-neon", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium", Source: "fallback"},
			{Agent: "antigravity", ID: "gemini-4-carbon", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "high", Source: "fallback"},
			{Agent: "antigravity", ID: "claude-sonnet-5-5", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium", Source: "fallback"},
			{Agent: "antigravity", ID: "claude-opus-5-5", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "high", Source: "fallback"},
			{Agent: "codex", ID: "gpt-6.2-sol", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium", Source: "fallback"},
			{Agent: "opencode", ID: "opencode-go/glm-5.4", Source: "fallback"},
		}
	}
}
