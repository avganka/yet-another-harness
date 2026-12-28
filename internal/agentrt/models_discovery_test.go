package agentrt

import (
	"testing"

	"yah/internal/core"
	"yah/internal/role"
)

func TestParseOrcaAndOpenCodeModels(t *testing.T) {
	orcaRaw := []byte(`{
		"ok": true,
		"result": [
			{
				"agent": "codex",
				"models": [
					{"id": "gpt-6.3-astra", "label": "GPT-6.3-Astra", "defaultEffort": "medium", "efforts": [{"value": "low"}, {"value": "medium"}, {"value": "high"}]}
				]
			},
			{
				"agent": "antigravity",
				"models": [
					{"id": "gemini-4-neon", "label": "Gemini Neon", "defaultEffort": "medium", "efforts": [{"value": "medium"}]}
				]
			}
		]
	}`)
	parsed := ParseOrcaModelsJSON(orcaRaw)
	if len(parsed) != 2 || parsed[0].Agent != "codex" || parsed[0].ID != "gpt-6.3-astra" || len(parsed[0].Efforts) != 3 {
		t.Fatalf("unexpected orca models parse: %+v", parsed)
	}

	ocRaw := "opencode-go/glm-5.4\nopencode-go/claude-haiku-5-5\nopencode-go/glm-5.4\nnot a model line\n"
	ocModels := ParseOpenCodeModelsText(ocRaw)
	if len(ocModels) != 2 || ocModels[0].ID != "opencode-go/claude-haiku-5-5" || ocModels[1].ID != "opencode-go/glm-5.4" {
		t.Fatalf("unexpected opencode models parse: %+v", ocModels)
	}
}

func TestRoleModelsConfigUsedStrictlyWithoutHardcodedDefaults(t *testing.T) {
	cfg := core.DefaultGateConfig()
	cfg.RoleModels = map[string][]core.RoleModelConfig{
		"builder": {
			{Agent: "antigravity", Model: "claude-sonnet-5-5", Effort: "high"},
			{Agent: "codex", Model: "gpt-custom", Effort: "medium"},
		},
	}
	cands, err := role.SelectCandidates("builder", map[string]bool{"antigravity": true, "codex": true, "opencode": true}, nil, nil, nil, 0, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 2 {
		t.Fatalf("expected strictly the 2 user-configured models (no hardcoded defaults), got %+v", cands)
	}
	if cands[0].Agent != "antigravity" || cands[0].Model != "claude-sonnet-5-5" || cands[0].Effort != "high" {
		t.Fatalf("expected user-configured builder model first, got %+v", cands[0])
	}
	if cands[1].Agent != "codex" || cands[1].Model != "gpt-custom" || cands[1].Effort != "medium" {
		t.Fatalf("expected user-configured fallback model second, got %+v", cands[1])
	}
}
