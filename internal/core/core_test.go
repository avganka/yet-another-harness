package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type fakePlugin struct {
	name    string
	applied bool
	applyFn func(ctx *Context) error
}

func (p *fakePlugin) Name() string { return p.name }
func (p *fakePlugin) Apply(ctx *Context) error {
	p.applied = true
	if p.applyFn != nil {
		return p.applyFn(ctx)
	}
	return nil
}

func TestContextRegisterAndDuplicatePrevention(t *testing.T) {
	ctx := NewContext("/tmp/demo", nil, nil, nil, nil, DefaultGateConfig())
	p1 := &fakePlugin{name: "alpha"}
	p2 := &fakePlugin{name: "beta"}
	if err := ctx.Register(p1, p2); err != nil {
		t.Fatalf("unexpected register error: %v", err)
	}
	if !p1.applied || !p2.applied || !ctx.HasPlugin("alpha") || !ctx.HasPlugin("beta") {
		t.Fatalf("expected plugins to be applied and tracked")
	}
	if err := ctx.Register(&fakePlugin{name: "alpha"}); err == nil {
		t.Fatalf("expected duplicate plugin registration to fail")
	}
}

func TestHookBusPriorityAndStability(t *testing.T) {
	bus := NewHookBus()
	var order []string

	bus.OnValidateDone(20, func(context.Context, *Context, *TransitionEvent) error {
		order = append(order, "p20-a")
		return nil
	})
	bus.OnValidateDone(10, func(context.Context, *Context, *TransitionEvent) error {
		order = append(order, "p10")
		return nil
	})
	bus.OnValidateDone(20, func(context.Context, *Context, *TransitionEvent) error {
		order = append(order, "p20-b")
		return nil
	})

	hctx := NewContext("/tmp/demo", nil, nil, nil, nil, DefaultGateConfig())
	if err := bus.EmitValidateDone(context.Background(), hctx, &TransitionEvent{Slug: "demo"}); err != nil {
		t.Fatalf("unexpected emit error: %v", err)
	}
	want := []string{"p10", "p20-a", "p20-b"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("got order %v, want %v", order, want)
	}
}

func TestHookBusStopsOnError(t *testing.T) {
	bus := NewHookBus()
	calledSecond := false
	bus.OnBeforeTransition(1, func(context.Context, *Context, *TransitionEvent) error {
		return errors.New("boom")
	})
	bus.OnBeforeTransition(2, func(context.Context, *Context, *TransitionEvent) error {
		calledSecond = true
		return nil
	})
	hctx := NewContext("/tmp/demo", nil, nil, nil, nil, DefaultGateConfig())
	err := bus.EmitBeforeTransition(context.Background(), hctx, &TransitionEvent{})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("expected boom error, got %v", err)
	}
	if calledSecond {
		t.Fatalf("second handler should not have been called")
	}
}

func TestLoadGateConfigDefaultsAndCustom(t *testing.T) {
	dir := t.TempDir()
	cfg, err := LoadGateConfig(dir)
	if err != nil {
		t.Fatalf("unexpected error for missing config: %v", err)
	}
	if cfg.TimeoutSeconds != 120 || cfg.FreshBuilderOnFix != "auto" || cfg.FSObservation != "workspace" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	raw := `{
		"routine_checks": ["go test ./..."],
		"timeout_seconds": 45,
		"fresh_builder_on_fix": "always",
		"fs_observation": "always",
		"hooks": {
			"validate_done": [{"matcher": "builder", "command": "echo ok", "timeout": 15}]
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadGateConfig(dir)
	if err != nil {
		t.Fatalf("unexpected error loading config: %v", err)
	}
	if !cfg.HasRoutineChecks || len(cfg.RoutineChecks) != 1 || cfg.RoutineChecks[0] != "go test ./..." {
		t.Fatalf("unexpected routine_checks: %+v", cfg)
	}
	if cfg.TimeoutSeconds != 45 || cfg.FreshBuilderOnFix != "always" || cfg.FSObservation != "always" {
		t.Fatalf("unexpected custom fields: %+v", cfg)
	}
	if len(cfg.Hooks["validate_done"]) != 1 || cfg.Hooks["validate_done"][0].Command != "echo ok" {
		t.Fatalf("unexpected hooks: %+v", cfg.Hooks)
	}
}

func TestLoadGateConfigInvalidGitEnumIncludesFieldAndAllowedValues(t *testing.T) {
	cases := []struct {
		body    string
		field   string
		allowed string
	}{
		{`{"git":{"push_policy":"never"}}`, "git.push_policy", "deny, feature-only, allow"},
		{`{"git":{"finish_mode":"merge"}}`, "git.finish_mode", "local-merge, pr, manual"},
		{`{"git":{"sync_strategy":"fast-forward"}}`, "git.sync_strategy", "merge, rebase"},
		{`{"git":{"merge_strategy":"rebase"}}`, "git.merge_strategy", "no-ff, ff-only, squash"},
		{`{"git":{"commit_artifacts":"auto"}}`, "git.commit_artifacts", "local-only, always, never"},
		{`{"git":{"commit_preset":"angular"}}`, "git.commit_preset", "conventional"},
		{`{"git":{"pr":{"provider":"bitbucket"}}}`, "git.pr.provider", "auto, github, gitlab"},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(tc.body), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadGateConfig(dir)
		if err == nil {
			t.Fatalf("expected error for %s", tc.body)
		}
		msg := err.Error()
		if !strings.Contains(msg, tc.field) || !strings.Contains(msg, tc.allowed) {
			t.Fatalf("error %q must mention %q and allowed values %q", msg, tc.field, tc.allowed)
		}
	}
}

func TestFileStateStoreLockAndAtomicSave(t *testing.T) {
	dir := t.TempDir()
	git := NewExecGitRunner()
	ctx := context.Background()
	if _, err := git.Run(ctx, dir, "init", "-b", "main"); err != nil {
		t.Fatalf("git init failed: %v", err)
	}

	store := NewFileStateStore(git)
	err := store.WithLock(ctx, dir, "demo-feature", func(state *FlowState, save func(string) error) error {
		state.Rev = "1"
		state.Token = "secret-token"
		state.Fixes = 1
		return save("building")
	})
	if err != nil {
		t.Fatalf("WithLock failed: %v", err)
	}

	path, err := store.StatePath(ctx, dir, "demo-feature")
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Stage != "building" || loaded.Rev != "1" || loaded.Fixes != 1 || loaded.Token != "secret-token" {
		t.Fatalf("unexpected loaded state: %+v", loaded)
	}
	pub := loaded.PublicMap()
	if _, hasToken := pub["token"]; hasToken {
		t.Fatalf("PublicMap must omit token")
	}
	if pub["stage"] != "building" {
		t.Fatalf("PublicMap missing stage: %v", pub)
	}
}

func TestSingleRepoScopeAndMarkdownHelpers(t *testing.T) {
	scope := NewSingleRepoScope("/repo/demo", "")
	if scope.IsWorkspace() || scope.DefaultBranch() != "main" {
		t.Fatalf("unexpected scope defaults")
	}
	targets := scope.Targets(&FlowState{}, nil, "aaa", "bbb")
	if len(targets) != 1 || targets[0].BaseSHA != "aaa" || targets[0].EndSHA != "bbb" || !targets[0].IsWorkspaceRoot {
		t.Fatalf("unexpected targets: %+v", targets)
	}

	spec := "# Спецификация\n- Ревизия — 2\n- Состояние — `черновик`\n\n## Критерии приёмки\n- первый критерий\n2. второй критерий\n\n## Риски\n- риск\n"
	rev, err := FieldFromText("spec.md", spec, "Ревизия")
	if err != nil || rev != "2" {
		t.Fatalf("unexpected rev: %q, err=%v", rev, err)
	}
	state, err := FieldFromText("spec.md", spec, "Состояние")
	if err != nil || state != "черновик" {
		t.Fatalf("unexpected state: %q, err=%v", state, err)
	}
	crit := CriterionLines(spec)
	if !reflect.DeepEqual(crit, []int{6, 7}) {
		t.Fatalf("unexpected criterion lines: %v", crit)
	}
	secs := SplitH2Sections(spec)
	if len(secs) != 2 || secs[0].Title != "Критерии приёмки" || secs[1].Title != "Риски" {
		t.Fatalf("unexpected H2 sections: %+v", secs)
	}
}

func TestValidSlugAndShellQuote(t *testing.T) {
	if !ValidSlug("csv-export-2") || ValidSlug("Bad_Slug") || ValidSlug("-leading") {
		t.Fatalf("slug validation mismatch")
	}
	if got := ShellQuote("hello world"); got != "'hello world'" {
		t.Fatalf("unexpected ShellQuote: %q", got)
	}
	if got := ShellQuote("plain-arg_1"); got != "plain-arg_1" {
		t.Fatalf("unexpected ShellQuote for plain arg: %q", got)
	}
}

func TestCouncilConfigValidationAndLoad(t *testing.T) {
	dir := t.TempDir()
	valid := `{"council":{"timeout_seconds":90,"members":[{"cli":"claude","model":"sonnet","lens":"critic"},{"cli":"codex","lens":"minimalist"}]}}`
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(valid), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadGateConfig(dir)
	if err != nil {
		t.Fatalf("expected valid council config, got: %v", err)
	}
	if cfg.Council == nil || cfg.Council.TimeoutSeconds != 90 || len(cfg.Council.Members) != 2 {
		t.Fatalf("unexpected loaded council config: %+v", cfg.Council)
	}

	badCLI := `{"council":{"members":[{"cli":"nonexistent"}]}}`
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(badCLI), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGateConfig(dir); err == nil {
		t.Fatal("expected error for invalid council CLI")
	}

	badLens := `{"council":{"members":[{"cli":"claude","lens":"yesman"}]}}`
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(badLens), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGateConfig(dir); err == nil {
		t.Fatal("expected error for invalid council lens")
	}

	badTimeout := `{"council":{"timeout_seconds":-5}}`
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(badTimeout), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGateConfig(dir); err == nil {
		t.Fatal("expected error for negative council timeout_seconds")
	}

	badModelFlag := `{"council":{"members":[{"cli":"claude","model":"--dangerously-skip-permissions"}]}}`
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(badModelFlag), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGateConfig(dir); err == nil {
		t.Fatal("expected error for leading-dash council model")
	}
}

func TestConfigVersionValidationAndSchema(t *testing.T) {
	dir := t.TempDir()
	// Default when omitted is 0.
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadGateConfig(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ConfigVersion != 0 {
		t.Fatalf("expected default ConfigVersion 0, got %d", cfg.ConfigVersion)
	}

	// Explicit positive version loads cleanly.
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"config_version": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadGateConfig(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ConfigVersion != 1 {
		t.Fatalf("expected ConfigVersion 1, got %d", cfg.ConfigVersion)
	}

	// Negative version fails validation.
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"config_version": -1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGateConfig(dir); err == nil {
		t.Fatal("expected error for negative config_version")
	}

	schema := ConfigSchema()
	fields, ok := schema["fields"].(map[string]any)
	if !ok {
		t.Fatalf("expected fields map in ConfigSchema")
	}
	if _, ok := fields["config_version"]; !ok {
		t.Fatalf("expected config_version in ConfigSchema fields")
	}
}

func TestWarnBaseOverlapConfigMergeAndSchema(t *testing.T) {
	if !(GitConfig{}).WarnBaseOverlapEnabled() {
		t.Fatal("expected WarnBaseOverlapEnabled() to default to true")
	}
	f := false
	tr := true
	baseFalse := &GitConfig{WarnBaseOverlap: &f}
	if merged := MergeGitConfig(baseFalse, nil); merged.WarnBaseOverlapEnabled() {
		t.Fatal("expected explicit false in base to survive nil override")
	}
	if merged := MergeGitConfig(baseFalse, &GitConfig{DefaultBranch: "develop"}); merged.WarnBaseOverlapEnabled() {
		t.Fatal("expected explicit false in base to survive override without warn_base_overlap")
	}
	if merged := MergeGitConfig(&GitConfig{WarnBaseOverlap: &tr}, baseFalse); merged.WarnBaseOverlapEnabled() {
		t.Fatal("expected explicit false in override to override true in base")
	}
	if _, err := QueryConfigSchema("git.warn_base_overlap"); err != nil {
		t.Fatalf("QueryConfigSchema(git.warn_base_overlap): %v", err)
	}
}
