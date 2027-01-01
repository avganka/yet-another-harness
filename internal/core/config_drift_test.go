package core

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func structJSONFields(t reflect.Type) map[string]bool {
	out := make(map[string]bool)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name != "" && name != "-" {
			out[name] = true
		}
	}
	return out
}

func checkSchemaSectionMatchesStruct(schemaMap map[string]any, st reflect.Type, prefix string) []string {
	var errs []string
	expected := structJSONFields(st)
	for k := range expected {
		if _, ok := schemaMap[k]; !ok {
			errs = append(errs, prefix+k+" present in Go struct but missing from ConfigSchema()")
		}
	}
	for k := range schemaMap {
		if !expected[k] {
			errs = append(errs, prefix+k+" present in ConfigSchema() but missing from Go struct")
		}
	}
	sort.Strings(errs)
	return errs
}

func collectDocCorpus(t *testing.T, repoRoot string) string {
	t.Helper()
	var buf strings.Builder
	addFile := func(p string) {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read doc %s: %v", p, err)
		}
		buf.Write(data)
		buf.WriteByte('\n')
	}
	addFile(filepath.Join(repoRoot, "README.md"))
	for _, glob := range []string{
		filepath.Join(repoRoot, "docs", "*.md"),
		filepath.Join(repoRoot, "internal", "templates", "files", "docs", "agent-workflow", "*.md"),
	} {
		matches, err := filepath.Glob(glob)
		if err != nil {
			t.Fatalf("glob %s: %v", glob, err)
		}
		for _, m := range matches {
			addFile(m)
		}
	}
	return buf.String()
}

func checkDocsContainFields(corpus string, fields []string) []string {
	var missing []string
	for _, f := range fields {
		if !strings.Contains(corpus, f) {
			missing = append(missing, f)
		}
	}
	sort.Strings(missing)
	return missing
}

func TestConfigSchemaQueryAndDocsDrift(t *testing.T) {
	schema := ConfigSchema()
	fields, ok := schema["fields"].(map[string]any)
	if !ok {
		t.Fatal("ConfigSchema() missing fields map")
	}

	// 1. Struct JSON fields <-> ConfigSchema() 1-to-1.
	for _, errMsg := range checkSchemaSectionMatchesStruct(fields, reflect.TypeOf(GateConfig{}), "") {
		t.Error(errMsg)
	}
	if gitSchema, ok := fields["git"].(map[string]any); ok {
		for _, errMsg := range checkSchemaSectionMatchesStruct(gitSchema, reflect.TypeOf(GitConfig{}), "git.") {
			t.Error(errMsg)
		}
		if prSchema, ok := gitSchema["pr"].(map[string]any); ok {
			for _, errMsg := range checkSchemaSectionMatchesStruct(prSchema, reflect.TypeOf(PRConfig{}), "git.pr.") {
				t.Error(errMsg)
			}
		} else {
			t.Error("ConfigSchema() missing git.pr map")
		}
	} else {
		t.Error("ConfigSchema() missing git map")
	}
	if autoSchema, ok := fields["auto"].(map[string]any); ok {
		for _, errMsg := range checkSchemaSectionMatchesStruct(autoSchema, reflect.TypeOf(AutoConfig{}), "auto.") {
			t.Error(errMsg)
		}
	} else {
		t.Error("ConfigSchema() missing auto map")
	}
	if councilSchema, ok := fields["council"].(map[string]any); ok {
		for _, errMsg := range checkSchemaSectionMatchesStruct(councilSchema, reflect.TypeOf(CouncilConfig{}), "council.") {
			t.Error(errMsg)
		}
	} else {
		t.Error("ConfigSchema() missing council map")
	}

	// 2. Every leaf key path in ConfigSchema() resolves in QueryConfig and QueryConfigSchema.
	var leafKeys []string
	var walkSchema func(prefix string, m map[string]any)
	walkSchema = func(prefix string, m map[string]any) {
		for k, v := range m {
			full := k
			if prefix != "" {
				full = prefix + "." + k
			}
			sub, isMap := v.(map[string]any)
			if !isMap {
				continue
			}
			// Leaf schema entries describe a field via "type" or "description" (maps like git, git.pr, auto, council do not have "type" at container level).
			if _, hasType := sub["type"]; hasType {
				leafKeys = append(leafKeys, full)
				continue
			}
			walkSchema(full, sub)
		}
	}
	walkSchema("", fields)
	sort.Strings(leafKeys)

	defCfg := DefaultGateConfig()
	for _, key := range leafKeys {
		if _, _, err := QueryConfig(defCfg, key); err != nil {
			t.Errorf("QueryConfig(DefaultGateConfig(), %q) failed: %v", key, err)
		}
		if _, err := QueryConfigSchema(key); err != nil {
			t.Errorf("QueryConfigSchema(%q) failed: %v", key, err)
		}
	}

	// Check every BranchConfig JSON field via git.branches.<role>.<field>.
	branchCfg := DefaultGateConfig()
	branchCfg.Git = &GitConfig{
		Branches: map[string]BranchConfig{
			"feature": {Branch: "feature/{slug}", Into: "main"},
		},
	}
	for field := range structJSONFields(reflect.TypeOf(BranchConfig{})) {
		key := "git.branches.feature." + field
		if _, _, err := QueryConfig(branchCfg, key); err != nil {
			t.Errorf("QueryConfig(branchCfg, %q) failed: %v", key, err)
		}
	}

	// 3. Every .yah.json field name is documented in repository docs.
	repoRoot := filepath.Clean(filepath.Join("..", ".."))
	corpus := collectDocCorpus(t, repoRoot)

	var allDocFields []string
	for k := range structJSONFields(reflect.TypeOf(GateConfig{})) {
		allDocFields = append(allDocFields, k)
	}
	for k := range structJSONFields(reflect.TypeOf(GitConfig{})) {
		allDocFields = append(allDocFields, k)
	}
	for k := range structJSONFields(reflect.TypeOf(PRConfig{})) {
		allDocFields = append(allDocFields, k)
	}
	for k := range structJSONFields(reflect.TypeOf(AutoConfig{})) {
		allDocFields = append(allDocFields, k)
	}
	for k := range structJSONFields(reflect.TypeOf(CouncilConfig{})) {
		allDocFields = append(allDocFields, k)
	}
	for k := range structJSONFields(reflect.TypeOf(BranchConfig{})) {
		allDocFields = append(allDocFields, k)
	}
	for k := range structJSONFields(reflect.TypeOf(CouncilMemberConfig{})) {
		allDocFields = append(allDocFields, k)
	}
	for k := range structJSONFields(reflect.TypeOf(RoleModelConfig{})) {
		allDocFields = append(allDocFields, k)
	}
	for k := range structJSONFields(reflect.TypeOf(RuntimeModelConfig{})) {
		allDocFields = append(allDocFields, k)
	}
	for k := range structJSONFields(reflect.TypeOf(ShellHookConfig{})) {
		allDocFields = append(allDocFields, k)
	}
	if missing := checkDocsContainFields(corpus, allDocFields); len(missing) > 0 {
		t.Errorf("config fields missing from docs (README.md, docs/*.md, internal/templates/files/docs/agent-workflow/*.md): %v", missing)
	}

	// 4. Canary: drift helpers must fail on artificial schema or docs mismatch.
	badSchema := map[string]any{"default_branch": map[string]any{"type": "string"}, "ghost_field": map[string]any{"type": "string"}}
	if errs := checkSchemaSectionMatchesStruct(badSchema, reflect.TypeOf(GitConfig{}), "git."); len(errs) == 0 {
		t.Fatal("canary failed: checkSchemaSectionMatchesStruct did not detect artificial mismatch")
	}
	if missing := checkDocsContainFields("only mentions default_branch", []string{"undocumented_canary_field"}); len(missing) == 0 {
		t.Fatal("canary failed: checkDocsContainFields did not detect undocumented field")
	}
}
