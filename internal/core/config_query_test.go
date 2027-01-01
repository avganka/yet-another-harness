package core

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestQueryConfigDefaultsAndExplicitValues(t *testing.T) {
	dir := t.TempDir()
	cfg, err := LoadGateConfig(dir)
	if err != nil {
		t.Fatalf("LoadGateConfig(empty): %v", err)
	}

	cases := []struct {
		key     string
		want    any
		wantSet bool
	}{
		{"git.default_branch", "main", true},
		{"config_version", 0, true},
		{"git.sync_strategy", "merge", true},
		{"git.finish_mode", "local-merge", true},
		{"git.fetch_before_branch", true, true},
		{"timeout_seconds", 120, true},
		{"runtime", "auto", true},
		{"auto.stop_at", "accepted", true},
		{"preview_url", "http://127.0.0.1:{port}", true},
		{"preview_ready_timeout", 30, true},
		{"packs", []string{"auto"}, true},
		{"git.ticket_pattern", nil, false},
		{"git.commit_pattern", nil, false},
		{"git.rules_note", nil, false},
		{"preview_command", nil, false},
		{"git.pr.connector", nil, false},
		{"council.members", nil, false},
		{"hooks", nil, false},
		{"role_models", nil, false},
		{"git.branches.hotfix", nil, false},
		{"role_models.builder", nil, false},
		{"hooks.validate_done", nil, false},
	}

	for _, tc := range cases {
		got, set, err := QueryConfig(cfg, tc.key)
		if err != nil {
			t.Errorf("QueryConfig(%q) unexpected error: %v", tc.key, err)
			continue
		}
		if set != tc.wantSet {
			t.Errorf("QueryConfig(%q) set=%v, want %v (val=%v)", tc.key, set, tc.wantSet, got)
			continue
		}
		if set && !reflect.DeepEqual(got, tc.want) {
			t.Errorf("QueryConfig(%q) = %#v, want %#v", tc.key, got, tc.want)
		}
	}

	// Explicit packs: [], fetch_before_branch: false, preview overrides, and git.branches.<role>.
	yahJSON := `{
		"packs": [],
		"preview_url": "http://localhost:{port}/app",
		"preview_ready_timeout": 15,
		"git": {
			"fetch_before_branch": false,
			"sync_strategy": "rebase",
			"branches": {
				"feature": {"branch": "feat/{slug}", "into": "release"},
				"release": {"branch": "release/v*"}
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(yahJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg2, err := LoadGateConfig(dir)
	if err != nil {
		t.Fatalf("LoadGateConfig(.yah.json): %v", err)
	}

	explicitCases := []struct {
		key  string
		want any
	}{
		{"packs", []string{}},
		{"git.fetch_before_branch", false},
		{"git.sync_strategy", "rebase"},
		{"preview_url", "http://localhost:{port}/app"},
		{"preview_ready_timeout", 15},
		{"git.branches.feature.branch", "feat/{slug}"},
		{"git.branches.feature.protected", false},
		{"git.branches.release.branch", "release/v*"},
		{"git.branches.release.protected", true},
	}
	for _, tc := range explicitCases {
		got, set, err := QueryConfig(cfg2, tc.key)
		if err != nil || !set {
			t.Errorf("QueryConfig(%q) = (%v, %v, %v), want set=true", tc.key, got, set, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("QueryConfig(%q) = %#v, want %#v", tc.key, got, tc.want)
		}
	}
}

func TestQueryConfigInvalidKeys(t *testing.T) {
	cfg := DefaultGateConfig()
	badKeys := []string{
		"",
		".git",
		"git.",
		"git..sync_strategy",
		"foo.bar",
		"git.sync_stratgy",
		"git.pr.unknown",
		"auto.unknown",
		"git.branches.release.unknown",
		"council.unknown",
		"embedded_docs",
	}
	for _, key := range badKeys {
		if _, _, err := QueryConfig(cfg, key); err == nil {
			t.Errorf("QueryConfig(%q) expected error, got nil", key)
		}
	}
}

func TestQueryConfigSchema(t *testing.T) {
	// Full schema
	full, err := QueryConfigSchema()
	if err != nil {
		t.Fatalf("QueryConfigSchema(): %v", err)
	}
	m, ok := full.(map[string]any)
	if !ok || m["fields"] == nil {
		t.Fatalf("QueryConfigSchema() unexpected shape: %T", full)
	}

	// Single field
	node, err := QueryConfigSchema("git.sync_strategy")
	if err != nil {
		t.Fatalf("QueryConfigSchema(git.sync_strategy): %v", err)
	}
	nm, ok := node.(map[string]any)
	if !ok || nm["default"] != "merge" {
		t.Fatalf("QueryConfigSchema(git.sync_strategy) = %#v", node)
	}

	// Section
	sec, err := QueryConfigSchema("auto")
	if err != nil {
		t.Fatalf("QueryConfigSchema(auto): %v", err)
	}
	if sm, ok := sec.(map[string]any); !ok || sm["stop_at"] == nil {
		t.Fatalf("QueryConfigSchema(auto) = %#v", sec)
	}

	// Multiple keys
	multi, err := QueryConfigSchema("git.sync_strategy", "git.finish_mode")
	if err != nil {
		t.Fatalf("QueryConfigSchema(multi): %v", err)
	}
	if mm, ok := multi.(map[string]any); !ok || len(mm) != 2 || mm["git.sync_strategy"] == nil || mm["git.finish_mode"] == nil {
		t.Fatalf("QueryConfigSchema(multi) = %#v", multi)
	}

	// Errors: unknown key & descending below leaf descriptor
	for _, bad := range []string{"", "git.", "foo.bar", "packs.foo", "git.sync_strategy.bar", "embedded_docs"} {
		if _, err := QueryConfigSchema(bad); err == nil {
			t.Errorf("QueryConfigSchema(%q) expected error, got nil", bad)
		}
	}
}

func TestLoadGateConfigIgnoresLegacyEmbeddedDocs(t *testing.T) {
	t.Run("yah_json_true", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"embedded_docs":true,"timeout_seconds":90,"runtime":"codex"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadGateConfig(dir)
		if err != nil {
			t.Fatalf("LoadGateConfig(.yah.json): %v", err)
		}
		if cfg.TimeoutSeconds != 90 || cfg.Runtime != "codex" {
			t.Fatalf("expected remaining fields preserved, got timeout=%d runtime=%q", cfg.TimeoutSeconds, cfg.Runtime)
		}
	})

	t.Run("workflow_config_false", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "docs/agent-workflow"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "docs/agent-workflow/config.json"), []byte(`{"embedded_docs":false,"timeout_seconds":45}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadGateConfig(dir)
		if err != nil {
			t.Fatalf("LoadGateConfig(docs/agent-workflow/config.json): %v", err)
		}
		if cfg.TimeoutSeconds != 45 {
			t.Fatalf("expected timeout_seconds=45, got %d", cfg.TimeoutSeconds)
		}
	})
}

func TestQueryConfigRuntimeModelsUnknownFieldWithoutRole(t *testing.T) {
	cfg := DefaultGateConfig()
	if _, _, err := QueryConfig(cfg, "runtime_models.missing.unknown_field"); err == nil {
		t.Fatal("expected unknown key error for invalid runtime_models field even when role is absent")
	}
	if v, ok, err := QueryConfig(cfg, "runtime_models.missing.model"); err != nil || ok || v != nil {
		t.Fatalf("expected (nil, false, nil) for missing role valid field, got (%v, %v, %v)", v, ok, err)
	}
}
