package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestNormalizeAgentID(t *testing.T) {
	cases := map[string]string{
		"agy":          "antigravity",
		" AGY ":        "antigravity",
		"antigravity":  "antigravity",
		"Antigravity":  "antigravity",
		" Codex ":      "codex",
		"claude":       "claude",
		"opencode":     "opencode",
		"manual":       "manual",
		"":             "",
	}
	for in, want := range cases {
		if got := NormalizeAgentID(in); got != want {
			t.Errorf("NormalizeAgentID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeModelEffort(t *testing.T) {
	cases := []struct {
		agent, model, effort string
		wantM, wantE         string
	}{
		{"antigravity", "gemini-4-neon-low", "", "gemini-4-neon", "low"},
		{"agy", "gemini-4-neon-medium", "", "gemini-4-neon", "medium"},
		{"agy", "gemini-4-neon-high", "", "gemini-4-neon", "high"},
		{"antigravity", "gemini-4-neon-xhigh", "", "gemini-4-neon", "xhigh"},
		{"antigravity", "gemini-4-neon-high", "low", "gemini-4-neon", "low"},
		{"antigravity", "-high", "", "-high", ""},
		{"antigravity", "gemini-pro-orchestrator-neon", "", "gemini-pro-orchestrator-neon", ""},
		{"antigravity", "gemini-4-neon-max", "", "gemini-4-neon-max", ""},
		{"opencode", "opencode-go/glm-5.4#high", "", "opencode-go/glm-5.4", "high"},
		{"opencode", "opencode-go/glm-5.4#high", "low", "opencode-go/glm-5.4", "low"},
		{"opencode", "opencode-go/qwen3.8-max", "", "opencode-go/qwen3.8-max", ""},
		{"opencode", "opencode-go/qwen4-max", "", "opencode-go/qwen4-max", ""},
		{"codex", "gpt-5-high", "", "gpt-5-high", ""},
		{"claude", "claude-sonnet-4-high", "", "claude-sonnet-4-high", ""},
	}
	for _, tc := range cases {
		gotM, gotE := NormalizeModelEffort(tc.agent, tc.model, tc.effort)
		if gotM != tc.wantM || gotE != tc.wantE {
			t.Errorf("NormalizeModelEffort(%q, %q, %q) = (%q, %q), want (%q, %q)",
				tc.agent, tc.model, tc.effort, gotM, gotE, tc.wantM, tc.wantE)
		}
	}
}

func TestLoadGateConfigNormalizesCouncilRoleAndRuntimeModels(t *testing.T) {
	dir := t.TempDir()
	raw := `{
		"council": {
			"members": [
				{"cli": "agy", "model": "gemini-4-neon-high", "lens": "minimalist"},
				{"agent": "antigravity", "cli": "agy", "model": "gemini-pro-orchestrator-neon", "lens": "architect"},
				{"agent": "opencode", "model": "opencode-go/glm-5.4#high", "lens": "critic"}
			]
		},
		"role_models": {
			"builder": [{"agent": "agy", "model": "gemini-4-neon-xhigh"}]
		},
		"runtime_models": {
			"planner": "gpt-5",
			"builder": {"model": "gpt-6.3-astra", "effort": "high"}
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadGateConfig(dir)
	if err != nil {
		t.Fatalf("LoadGateConfig: %v", err)
	}

	wantMembers := []CouncilMemberConfig{
		{Agent: "antigravity", Model: "gemini-4-neon", Effort: "high", Lens: "minimalist"},
		{Agent: "antigravity", Model: "gemini-pro-orchestrator-neon", Lens: "architect"},
		{Agent: "opencode", Model: "opencode-go/glm-5.4", Effort: "high", Lens: "critic"},
	}
	if !reflect.DeepEqual(cfg.Council.Members, wantMembers) {
		t.Fatalf("Council.Members = %#v, want %#v", cfg.Council.Members, wantMembers)
	}

	wantRoles := []RoleModelConfig{{Agent: "antigravity", Model: "gemini-4-neon", Effort: "xhigh"}}
	if !reflect.DeepEqual(cfg.RoleModels["builder"], wantRoles) {
		t.Fatalf("RoleModels[builder] = %#v, want %#v", cfg.RoleModels["builder"], wantRoles)
	}

	// Marshal RuntimeModels: planner -> string, builder -> object
	rmBytes, err := json.Marshal(cfg.RuntimeModels)
	if err != nil {
		t.Fatalf("json.Marshal(RuntimeModels): %v", err)
	}
	var rmRaw map[string]any
	if err := json.Unmarshal(rmBytes, &rmRaw); err != nil {
		t.Fatal(err)
	}
	if _, ok := rmRaw["planner"].(string); !ok {
		t.Errorf("expected planner to marshal as string, got %T (%v)", rmRaw["planner"], rmRaw["planner"])
	}
	if _, ok := rmRaw["builder"].(map[string]any); !ok {
		t.Errorf("expected builder to marshal as object, got %T (%v)", rmRaw["builder"], rmRaw["builder"])
	}

	// QueryConfig on runtime_models
	if got, set, err := QueryConfig(cfg, "runtime_models.planner"); err != nil || !set || got != "gpt-5" {
		t.Errorf("QueryConfig(runtime_models.planner) = (%v, %v, %v), want (gpt-5, true, nil)", got, set, err)
	}
	if got, set, err := QueryConfig(cfg, "runtime_models.planner.effort"); err != nil || set || got != nil {
		t.Errorf("QueryConfig(runtime_models.planner.effort) = (%v, %v, %v), want (nil, false, nil)", got, set, err)
	}
	if got, set, err := QueryConfig(cfg, "runtime_models.builder.model"); err != nil || !set || got != "gpt-6.3-astra" {
		t.Errorf("QueryConfig(runtime_models.builder.model) = (%v, %v, %v)", got, set, err)
	}
	if got, set, err := QueryConfig(cfg, "runtime_models.builder.effort"); err != nil || !set || got != "high" {
		t.Errorf("QueryConfig(runtime_models.builder.effort) = (%v, %v, %v)", got, set, err)
	}
}

func TestLoadGateConfigRejectsInvalidCouncilAndRuntimeModels(t *testing.T) {
	badConfigs := []string{
		`{"council":{"members":[{"agent":"codex","cli":"claude"}]}}`,
		`{"runtime_models":{"builder":""}}`,
		`{"runtime_models":{"builder":{"model":""}}}`,
		`{"runtime_models":{"builder":{"model":"-bad"}}}`,
		`{"runtime_models":{"builder":{"model":"gpt-5","effort":"-bad"}}}`,
		`{"role_models":{"builder":[{"agent":"-bad","model":"gpt-5"}]}}`,
		`{"role_models":{"builder":[{"agent":"codex","model":"-bad"}]}}`,
		`{"role_models":{"builder":[{"agent":"codex","model":"gpt-5","effort":"-bad"}]}}`,
	}
	for _, raw := range badConfigs {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadGateConfig(dir); err == nil {
			t.Errorf("expected error for %s, got nil", raw)
		}
	}
}
