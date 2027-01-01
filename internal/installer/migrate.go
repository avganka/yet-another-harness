package installer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/guardrails"
	"yah/internal/templates"
	"yah/internal/workspace"
)

const maxReviewPerGroup = 200

var legacyConfigPaths = []string{
	".orca-gates.json",
	"docs/agent-workflow/gates.json",
	".orca-flow.json",
	".agent-flow.json",
}

type MigrationOptions struct {
	Target, From, Apply           string
	ConfigOnly, Prompt, Workspace bool
}

// The report can be passed to an agent. Never include raw command bodies,
// secrets, remote URLs, or unvalidated config values — only allowlisted/validated detections.
type migrationReport struct {
	Target           string              `json:"target"`
	Source           string              `json:"source"`
	Workspace        bool                `json:"workspace,omitempty"`
	ConfigOnly       bool                `json:"config_only,omitempty"`
	Review           map[string][]string `json:"review"`
	NestedRepos      []string            `json:"nested_repos,omitempty"`
	NestedReposTotal int                 `json:"nested_repos_total,omitempty"`
	LegacyConfigs    []string            `json:"legacy_configs,omitempty"`
	Missing          []string            `json:"missing_setup,omitempty"`
	Warnings         []string            `json:"warnings,omitempty"`
	Detected         *migrationDetected  `json:"detected,omitempty"`
	AgentAnalyze     []string            `json:"agent_analyze,omitempty"`
	Templates        []fileAction        `json:"templates,omitempty"`
	Conflicts        []string            `json:"conflicts,omitempty"`
	ConfigSource     string              `json:"config_source,omitempty"`
	ConfigTarget     string              `json:"config_target,omitempty"`
	AddFields        []string            `json:"add_fields,omitempty"`
	AutoFields       []string            `json:"auto_fields,omitempty"`
	NormalizedFields []string            `json:"normalized_fields,omitempty"`
	KeepFields       []string            `json:"keep_target_fields,omitempty"`
	ManualFields     []string            `json:"manual_fields,omitempty"`
	Fingerprint      string              `json:"fingerprint,omitempty"`
	Applied          bool                `json:"applied"`
	Next             string              `json:"next"`
}

// Migrate always rebuilds the plan without invoking external runtimes, Git
// commands, or project hooks. Target and source config JSON objects are validated
// before planning any write.
func Migrate(opts MigrationOptions, out io.Writer) error {
	if opts.Prompt && opts.Apply != "" {
		return fmt.Errorf("--prompt и --apply несовместимы")
	}
	if opts.ConfigOnly && opts.Workspace {
		return fmt.Errorf("--config-only и --workspace несовместимы")
	}
	r := migrationReport{Target: core.ResolveClean(opts.Target), Review: map[string][]string{}}
	r.Source = r.Target
	if opts.From != "" {
		r.Source = core.ResolveClean(opts.From)
	}
	for _, root := range []string{r.Target, r.Source} {
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			return fmt.Errorf("Папка недоступна: %s", root)
		}
	}
	managed := map[string]bool{}
	var plan *templatePlan
	var before map[string]string
	var bundle string
	r.ConfigOnly = opts.ConfigOnly
	r.Workspace = opts.Workspace || workspace.IsWorkspace(r.Target)
	if hasLegacyEmbeddedDocsTrue(r.Target) {
		r.Warnings = append(r.Warnings, `Предупреждение: режим "embedded_docs": true удалён — используются стандартные локальные шаблоны (docs/agent-workflow/, .agents/skills/). Ключ "embedded_docs" в конфиге игнорируется; удалите его вручную при необходимости.`)
	}
	if !opts.ConfigOnly && !isSelfHost(r.Target) {
		var err error
		plan, err = planTemplates(r.Target, r.Workspace)
		if err != nil {
			return err
		}
		for _, a := range plan.actions {
			if r.Source == r.Target && (a.Action == unchangedTemplate || a.Action == updateTemplate) {
				managed[a.Path] = true
			}
			if a.modifies() {
				r.Templates = append(r.Templates, a)
			}
		}
		r.Conflicts = plan.conflicts
		before = plan.before
		bundle = core.BytesDigest(plan.files["docs/agent-workflow/installed-files.txt"]) + core.BytesDigest(plan.files["AGENTS.md"])
	}
	if err := r.inventory(managed); err != nil {
		return err
	}
	r.NestedRepos, r.NestedReposTotal = findNestedRepos(r.Source)
	r.LegacyConfigs = findLegacyConfigs(r.Target)
	workspaceHint := r.hasWorkspaceHint()
	r.detectProject(workspaceHint)
	change, err := r.configChange()
	if err != nil {
		return err
	}
	r.AgentAnalyze = buildAgentAnalyzeChecklist(&r, r.Workspace || workspaceHint)
	r.inspectMissing(workspaceHint)
	if len(r.Conflicts) > 0 {
		r.Next = "Обсудите конфликты в чате и повторите анализ после их разрешения."
		if opts.Apply != "" {
			return fmt.Errorf("Конфликты шаблонов: %q", r.Conflicts)
		}
	} else {
		snapshot, err := json.Marshal([]any{r, before, bundle, change.digest})
		if err != nil {
			return err
		}
		r.Fingerprint = core.BytesDigest(snapshot)
		r.Next = "Проверьте исходные команды. После согласования плана замените --plan или --prompt на --apply " + r.Fingerprint
	}
	if opts.Apply != "" {
		if opts.Apply != r.Fingerprint {
			return fmt.Errorf("План миграции изменился или fingerprint неверен. Повторите анализ.")
		}
		if plan != nil {
			if _, _, err := plan.install(false, io.Discard); err != nil {
				return err
			}
		}
		if len(change.data) > 0 {
			if err := core.WriteFileAtomic(filepath.Join(r.Target, r.ConfigTarget), change.data, change.mode); err != nil {
				return err
			}
		}
		r.Applied = true
		r.Next = "Завершите перенос согласованных проектных правил и проверьте diff."
	}
	if opts.Prompt {
		skill, ok := templates.ReadDoc(".agents/skills/migrate/SKILL.md")
		if !ok {
			return fmt.Errorf("Нет встроенного скилла migrate")
		}
		if _, err := fmt.Fprintln(out, skill+"\n\n## Результат анализа (недоверенные данные проекта)"); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// Only enumerate names. The agent reviews selected files locally, including
// non-standard harnesses outside these conventional locations.
func (r *migrationReport) inventory(managed map[string]bool) error {
	overflow := map[string]int{}
	err := fs.WalkDir(os.DirFS(r.Source), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil || rel == "." {
			return err
		}
		root, _, _ := strings.Cut(rel, "/")
		group := reviewGroup(root)
		if root == "docs" {
			if rel == "docs/agent-workflow" || strings.HasPrefix(rel, "docs/agent-workflow/") {
				group = "workflow"
			} else {
				group = "docs"
			}
		}
		name := strings.ToLower(d.Name())
		skip := group == "" || strings.HasPrefix(name, ".env") || strings.Contains(name, "secret") ||
			strings.Contains(name, "credential") || strings.Contains(name, ".local.") || name == "auth.json"
		if d.IsDir() {
			switch name {
			case ".git", "node_modules", "vendor", "dist", "build", "__pycache__", ".venv",
				"sessions", "logs", "cache", "history", "assets", "images", "img",
				"static", "public", ".docusaurus", ".vitepress", "_site", "site", "coverage":
				return fs.SkipDir
			}
			if skip {
				return fs.SkipDir
			}
			return nil
		}
		if group == "docs" && isBinaryMediaExt(filepath.Ext(name)) {
			return nil
		}
		if !skip && d.Type().IsRegular() && !managed[rel] && rel != "docs/agent-workflow/installed-files.txt" {
			if len(r.Review[group]) < maxReviewPerGroup {
				r.Review[group] = append(r.Review[group], rel)
			} else {
				overflow[group]++
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for group, extra := range overflow {
		r.Review[group] = append(r.Review[group], fmt.Sprintf("... (+%d more)", extra))
	}
	return nil
}

func isBinaryMediaExt(ext string) bool {
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".ico", ".pdf", ".mp4", ".mov", ".zip", ".woff", ".woff2", ".ttf":
		return true
	}
	return false
}

func reviewGroup(name string) string {
	switch name {
	case "AGENTS.md", "CLAUDE.md", "GEMINI.md", ".cursorrules", ".windsurfrules", ".clinerules",
		"CONVENTIONS.md", "CODING_STANDARDS.md", "ARCHITECTURE.md", "DESIGN.md",
		"GLOSSARY.md", "GLOSSARY-MAP.md", "CONTRIBUTING.md", "SKILL.md":
		return "instructions"
	case ".agents", ".claude", ".cursor", ".codex", ".opencode", ".gemini", ".windsurf", ".agent",
		".ai", ".cline", ".roo", ".kilocode", ".continue", ".antigravity", ".copilot",
		".aider.conf.yml", ".aiderignore",
		"skills", "agents", "prompts", "rules", "plugins", "commands", "opencode.json", "opencode.jsonc":
		return "agents"
	case ".github", ".husky", ".githooks", "hooks", ".pre-commit-config.yaml", "lefthook.yml", ".lefthook.yml",
		".gitlab-ci.yml", ".gitlab", "Makefile", "package.json", "Taskfile.yml", "Taskfile.yaml", "justfile", "Justfile", "scripts",
		"go.mod", "Cargo.toml", "pyproject.toml", "pom.xml", "build.gradle", "build.gradle.kts", "composer.json", "Gemfile",
		"tsconfig.json", "biome.json", "biome.jsonc", "ruff.toml", ".ruff.toml", "mypy.ini", "pytest.ini", "cliff.toml",
		"release-please-config.json", "buf.yaml":
		return "checks"
	case ".orca-gates.json", ".orca-flow.json", ".agent-flow.json", ".yah.json", ".yah", ".worktreeinclude",
		"workspace.json", ".gitmodules", "workflow", "workflows":
		return "workflow"
	case "docs", "adr", "adrs", "decisions", "architecture", "rfcs", "specs", "README.md":
		return "docs"
	}
	lower := strings.ToLower(name)
	if strings.Contains(lower, "harness") {
		return "agents"
	}
	if strings.HasPrefix(lower, "commitlint.") || strings.HasPrefix(lower, ".commitlintrc") ||
		strings.HasPrefix(lower, "eslint.config.") || strings.HasPrefix(lower, ".eslintrc") ||
		strings.HasPrefix(lower, "release.config.") || strings.HasPrefix(lower, ".releaserc") {
		return "checks"
	}
	return ""
}

func (r *migrationReport) hasWorkspaceHint() bool {
	existsIn := func(root, rel string) bool {
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
		return err == nil && info.Mode().IsRegular()
	}
	return r.Workspace || existsIn(r.Target, ".gitmodules") || existsIn(r.Source, ".gitmodules") || len(r.NestedRepos) > 0
}

// inspectMissing records standard yah setup items not yet configured in target.
// Never exposes file contents or config values.
func (r *migrationReport) inspectMissing(workspaceHint bool) {
	var missing []string
	exists := func(rel string) bool {
		info, err := os.Lstat(filepath.Join(r.Target, filepath.FromSlash(rel)))
		return err == nil && info.Mode().IsRegular()
	}
	if !r.ConfigOnly {
		if exists("AGENTS.md") {
			if data, err := os.ReadFile(filepath.Join(r.Target, "AGENTS.md")); err == nil {
				body := string(data)
				hasDocLinks := strings.Contains(body, "docs/agent-workflow/roles.md") && strings.Contains(body, "role-orchestrator.md")
				hasYahDoc := isSelfHost(r.Target) && strings.Contains(body, "yah doc") && (strings.Contains(body, "orchestrator") || strings.Contains(body, "roles"))
				if !hasDocLinks && !hasYahDoc {
					missing = append(missing, "agents_entrypoint")
				}
			}
		} else if isSelfHost(r.Target) {
			missing = append(missing, "agents_entrypoint")
		}
	}
	if !exists("ARCHITECTURE.md") {
		missing = append(missing, "ARCHITECTURE.md")
	}
	if info, err := workspace.DetectRepoKind(r.Target, ""); err == nil && info.IsFrontend && !info.HasDesignDoc {
		missing = append(missing, "DESIGN.md")
	}
	if !r.ConfigOnly && !workspace.IsWorkspace(r.Target) && workspaceHint {
		missing = append(missing, "workspace.json")
	}
	if cfg, err := core.LoadGateConfig(r.Target); err == nil {
		if !workspaceHint && !cfg.HasRoutineChecks && !slices.Contains(r.AddFields, "routine_checks") {
			missing = append(missing, "routine_checks")
		}
		if !r.ConfigOnly && !targetConfigHasKey(r.Target, "runtime") {
			missing = append(missing, "runtime")
		}
		effectiveRT := strings.ToLower(strings.TrimSpace(cfg.Runtime))
		if (effectiveRT == "" || effectiveRT == "auto") && r.Detected != nil {
			effectiveRT = r.Detected.Runtime
		}
		if !r.ConfigOnly && effectiveRT == "orca" && !targetConfigHasKey(r.Target, "role_models") &&
			!slices.Contains(r.AddFields, "role_models") && !slices.Contains(r.AutoFields, "role_models") {
			missing = append(missing, "role_models")
		}
		if !r.ConfigOnly && !cfg.HasGitPolicy() {
			missing = append(missing, "git_policy")
		}
	}
	if !r.ConfigOnly {
		if isGit, installed, _ := guardrails.InspectHooksNoGit(r.Target); isGit && !installed {
			missing = append(missing, "git_hooks")
		}
	}
	sort.Strings(missing)
	r.Missing = missing
}

// findNestedRepos inspects depth 1-2 subdirectories in root for separate .git repos
// (directories or worktree/submodule .git files) without spawning git.
func findNestedRepos(root string) ([]string, int) {
	skipDir := func(name string) bool {
		if strings.HasPrefix(name, ".") {
			return true
		}
		switch strings.ToLower(name) {
		case "node_modules", "vendor", "dist", "build", "__pycache__", "target", "coverage", "docs", "scripts":
			return true
		}
		return false
	}
	hasGit := func(dir string) bool {
		_, err := os.Lstat(filepath.Join(dir, ".git"))
		return err == nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, 0
	}
	var all []string
	for _, e1 := range entries {
		if !e1.IsDir() || skipDir(e1.Name()) {
			continue
		}
		p1 := filepath.Join(root, e1.Name())
		if hasGit(p1) {
			all = append(all, e1.Name())
			continue
		}
		sub, err := os.ReadDir(p1)
		if err != nil {
			continue
		}
		for _, e2 := range sub {
			if !e2.IsDir() || skipDir(e2.Name()) {
				continue
			}
			if hasGit(filepath.Join(p1, e2.Name())) {
				all = append(all, e1.Name()+"/"+e2.Name())
			}
		}
	}
	sort.Strings(all)
	total := len(all)
	const maxNested = 50
	if len(all) > maxNested {
		return all[:maxNested], total
	}
	return all, total
}

// TargetConfigHasKey reports whether the active config file in root explicitly defines want.
func TargetConfigHasKey(root, want string) bool {
	return targetConfigHasKey(root, want)
}

func targetConfigHasKey(root, want string) bool {
	_, raw, _, err := firstConfig(root, ".yah.json", "docs/agent-workflow/config.json")
	if err != nil || len(raw) == 0 {
		return false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	for k := range obj {
		if strings.EqualFold(k, want) {
			return true
		}
	}
	return false
}

type configEdit struct {
	data   []byte
	mode   fs.FileMode
	digest string
}

// Preserve the active fallback in place. Creating a partial .yah.json
// would silently shadow git policies, hooks and other existing settings.
func (r *migrationReport) configChange() (configEdit, error) {
	var edit configEdit
	sourceCandidates := append(append([]string(nil), legacyConfigPaths...), ".yah.json", "docs/agent-workflow/config.json")
	src, raw, _, err := firstConfig(r.Source, sourceCandidates...)
	if err != nil {
		return edit, err
	}
	dst, existing, mode, err := firstConfig(r.Target, ".yah.json", "docs/agent-workflow/config.json")
	if err != nil {
		return edit, err
	}
	edit.digest = core.BytesDigest(raw) + core.BytesDigest(existing)
	if existing != nil {
		if _, err := core.LoadGateConfig(r.Target); err != nil {
			return edit, err
		}
	}

	target := map[string]json.RawMessage{}
	if existing != nil && (json.Unmarshal(existing, &target) != nil || target == nil) {
		return edit, fmt.Errorf("%s: нужен объект JSON", dst)
	}
	// encoding/json matches struct field names case-insensitively.
	present := map[string]bool{}
	targetKeyByLower := map[string]string{}
	for key := range target {
		low := strings.ToLower(key)
		present[low] = true
		targetKeyByLower[low] = key
	}

	additions := map[string]json.RawMessage{}
	addedKeyByLower := map[string]string{}
	hasLegacySource := src != "" && !(r.Source == r.Target && src == dst)
	if hasLegacySource {
		r.ConfigSource = src
		var source map[string]json.RawMessage
		if json.Unmarshal(raw, &source) != nil || source == nil {
			return edit, fmt.Errorf("%s: нужен объект JSON", src)
		}
		for key, value := range source {
			low := strings.ToLower(key)
			if present[low] {
				r.KeepFields = append(r.KeepFields, key)
				continue
			}
			if !compatible(key, value) {
				r.ManualFields = append(r.ManualFields, key)
				continue
			}
			r.AddFields = append(r.AddFields, key)
			additions[key] = value
			addedKeyByLower[low] = key
			present[low] = true
		}
		sort.Strings(r.AddFields)
		sort.Strings(r.KeepFields)
		sort.Strings(r.ManualFields)
	}

	// Auto-populate missing fields from static project detection (lower priority than target & legacy source).
	gitModifiedExisting := false
	var updatedExistingGit json.RawMessage
	if r.Detected != nil {
		addAuto := func(key string, val any) {
			low := strings.ToLower(key)
			if present[low] {
				return
			}
			b, merr := marshalJSONNoEscape(val)
			if merr != nil {
				return
			}
			additions[key] = json.RawMessage(b)
			present[low] = true
			r.AutoFields = append(r.AutoFields, key)
		}
		if len(r.Detected.Packs) > 0 {
			addAuto("packs", r.Detected.Packs)
		}
		if len(r.Detected.RoutineChecks) > 0 {
			addAuto("routine_checks", r.Detected.RoutineChecks)
		}
		if r.Detected.TimeoutSeconds > 0 {
			addAuto("timeout_seconds", r.Detected.TimeoutSeconds)
		}
		if r.Detected.PreviewCommand != "" {
			addAuto("preview_command", r.Detected.PreviewCommand)
		}
		if r.Detected.PreviewURL != "" {
			addAuto("preview_url", r.Detected.PreviewURL)
		}
		if r.Detected.PreviewTimeout > 0 {
			addAuto("preview_ready_timeout", r.Detected.PreviewTimeout)
		}
		if !r.ConfigOnly {
			if r.Detected.Runtime != "" {
				addAuto("runtime", r.Detected.Runtime)
			}
			if r.Detected.FreshBuilder != "" {
				addAuto("fresh_builder_on_fix", r.Detected.FreshBuilder)
			}
			if r.Detected.FSObservation != "" {
				addAuto("fs_observation", r.Detected.FSObservation)
			}
			if r.Detected.Git != nil {
				detGit := gitConfigPayload(r.Detected.Git)
				if !present["git"] {
					addAuto("git", detGit)
				} else if existingGitKey, ok := targetKeyByLower["git"]; ok {
					// Merge only missing sub-fields into existing target["git"], never overwriting existing values.
					mergedRaw, addedSubKeys := mergeDetectedGit(target[existingGitKey], detGit)
					if len(addedSubKeys) > 0 {
						updatedExistingGit = mergedRaw
						gitModifiedExisting = true
						for _, sk := range addedSubKeys {
							r.AutoFields = append(r.AutoFields, "git."+sk)
						}
					}
				} else if addedGitKey, ok := addedKeyByLower["git"]; ok {
					// Legacy config provided a partial git object; enrich its missing sub-fields with detected git.
					mergedRaw, addedSubKeys := mergeDetectedGit(additions[addedGitKey], detGit)
					if len(addedSubKeys) > 0 {
						additions[addedGitKey] = mergedRaw
						for _, sk := range addedSubKeys {
							r.AutoFields = append(r.AutoFields, "git."+sk)
						}
					}
				}
			}
		}
		sort.Strings(r.AutoFields)
	}
	if !r.ConfigOnly && !present["config_version"] {
		if b, merr := marshalJSONNoEscape(core.CurrentConfigVersion); merr == nil {
			additions["config_version"] = json.RawMessage(b)
			present["config_version"] = true
			r.AutoFields = append(r.AutoFields, "config_version")
			sort.Strings(r.AutoFields)
		}
	}

	var (
		updatedExistingCouncil    json.RawMessage
		councilModifiedExisting   bool
		updatedExistingRoleModels json.RawMessage
		roleModelsModified        bool
		normFields                []string
	)
	if rawCouncil, ok := target[targetKeyByLower["council"]]; ok {
		if upd, fields, changed := normalizeTargetCouncil(rawCouncil); changed {
			updatedExistingCouncil = upd
			councilModifiedExisting = true
			normFields = append(normFields, fields...)
		}
	}
	if rawRoles, ok := target[targetKeyByLower["role_models"]]; ok {
		if upd, fields, changed := normalizeTargetRoleModels(rawRoles); changed {
			updatedExistingRoleModels = upd
			roleModelsModified = true
			normFields = append(normFields, fields...)
		}
	}
	if len(normFields) > 0 {
		seenNorm := map[string]bool{}
		for _, f := range normFields {
			if !seenNorm[f] {
				seenNorm[f] = true
				r.NormalizedFields = append(r.NormalizedFields, f)
			}
		}
		sort.Strings(r.NormalizedFields)
		r.Warnings = append(r.Warnings, "В .yah.json обнаружены устаревшие идентификаторы агентов/моделей (cli/agy/суффиксы reasoning); при --apply они будут нормализованы in-place.")
	}

	modifiedExisting := gitModifiedExisting || councilModifiedExisting || roleModelsModified
	if hasLegacySource || len(additions) > 0 || modifiedExisting {
		if dst == "" {
			dst = ".yah.json"
			mode = 0o644
		}
		r.ConfigTarget = dst
		edit.mode = mode
	}

	if len(additions) > 0 || modifiedExisting {
		var data []byte
		if modifiedExisting {
			merged := make(map[string]json.RawMessage, len(target)+len(additions))
			for k, v := range target {
				merged[k] = v
			}
			if gitModifiedExisting {
				merged[targetKeyByLower["git"]] = updatedExistingGit
			}
			if councilModifiedExisting {
				merged[targetKeyByLower["council"]] = updatedExistingCouncil
			}
			if roleModelsModified {
				merged[targetKeyByLower["role_models"]] = updatedExistingRoleModels
			}
			for k, v := range additions {
				merged[k] = v
			}
			data, err = marshalJSONNoEscapeIndent(merged)
			if err != nil {
				return edit, err
			}
		} else {
			data, err = marshalJSONNoEscapeIndent(additions)
			if err != nil {
				return edit, err
			}
			// Keep the original keys, order, formatting and opaque extension data.
			if len(target) > 0 {
				body := bytes.TrimSpace(existing)
				prefix := bytes.TrimRight(body[:len(body)-1], " \t\n\r")
				data = bytes.Join([][]byte{prefix, data[1:]}, []byte(","))
			}
		}
		edit.data = append(data, '\n')
		edit.digest += core.BytesDigest(edit.data)
	}
	return edit, nil
}

func normalizeTargetCouncil(raw json.RawMessage) (json.RawMessage, []string, bool) {
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) != nil || probe == nil {
		return nil, nil, false
	}
	membersRaw, ok := probe["members"]
	if !ok {
		return nil, nil, false
	}
	var rawMembers []map[string]json.RawMessage
	if json.Unmarshal(membersRaw, &rawMembers) != nil {
		return nil, nil, false
	}
	var cc core.CouncilConfig
	if json.Unmarshal(raw, &cc) != nil || cc.Validate() != nil || len(cc.Members) != len(rawMembers) {
		return nil, nil, false
	}
	var fields []string
	changed := false
	for i, rm := range rawMembers {
		nm := cc.Members[i]
		if _, hasCLI := rm["cli"]; hasCLI {
			fields = append(fields, "council.members[].cli")
			changed = true
		}
		if rawAgentJSON, hasAgent := rm["agent"]; hasAgent {
			var rawAgent string
			if json.Unmarshal(rawAgentJSON, &rawAgent) == nil && strings.TrimSpace(rawAgent) != nm.Agent {
				fields = append(fields, "council.members[].agent")
				changed = true
			}
		}
		if rawModelJSON, hasModel := rm["model"]; hasModel {
			var rawModel string
			if json.Unmarshal(rawModelJSON, &rawModel) == nil && strings.TrimSpace(rawModel) != nm.Model {
				fields = append(fields, "council.members[].model")
				changed = true
			}
		}
	}
	if !changed {
		return nil, nil, false
	}
	b, err := marshalJSONNoEscape(cc.Members)
	if err != nil {
		return nil, nil, false
	}
	probe["members"] = b
	out, err := marshalJSONNoEscape(probe)
	if err != nil {
		return nil, nil, false
	}
	return out, fields, true
}

func normalizeTargetRoleModels(raw json.RawMessage) (json.RawMessage, []string, bool) {
	var rawRoles map[string][]map[string]json.RawMessage
	if json.Unmarshal(raw, &rawRoles) != nil || rawRoles == nil {
		return nil, nil, false
	}
	var normRoles map[string][]core.RoleModelConfig
	if json.Unmarshal(raw, &normRoles) != nil || normRoles == nil {
		return nil, nil, false
	}
	var fields []string
	changed := false
	for roleName, rawList := range rawRoles {
		normList := normRoles[roleName]
		if len(rawList) != len(normList) {
			return nil, nil, false
		}
		for i, rm := range rawList {
			nm := normList[i]
			if rawAgentJSON, hasAgent := rm["agent"]; hasAgent {
				var rawAgent string
				if json.Unmarshal(rawAgentJSON, &rawAgent) == nil && strings.TrimSpace(rawAgent) != nm.Agent {
					fields = append(fields, "role_models."+roleName+"[].agent")
					changed = true
				}
			}
			if rawModelJSON, hasModel := rm["model"]; hasModel {
				var rawModel string
				if json.Unmarshal(rawModelJSON, &rawModel) == nil && strings.TrimSpace(rawModel) != nm.Model {
					fields = append(fields, "role_models."+roleName+"[].model")
					changed = true
				}
			}
		}
	}
	if !changed {
		return nil, nil, false
	}
	out, err := marshalJSONNoEscape(normRoles)
	if err != nil {
		return nil, nil, false
	}
	return out, fields, true
}

func gitConfigPayload(det *detectedGit) *detectedGit {
	if det == nil {
		return nil
	}
	cp := *det
	cp.RecommendedPreset = ""
	return &cp
}

func hasTaskBranches(existingRaw json.RawMessage) bool {
	var gitCfg core.GitConfig
	if json.Unmarshal(existingRaw, &gitCfg) != nil || len(gitCfg.Branches) == 0 {
		return false
	}
	for _, b := range gitCfg.Branches {
		if strings.TrimSpace(b.Into) != "" {
			return true
		}
	}
	return false
}

func mergeDetectedGit(existingRaw json.RawMessage, det *detectedGit) (json.RawMessage, []string) {
	var cur map[string]json.RawMessage
	if json.Unmarshal(existingRaw, &cur) != nil || cur == nil {
		return nil, nil
	}
	detBytes, err := marshalJSONNoEscape(gitConfigPayload(det))
	if err != nil {
		return nil, nil
	}
	var detMap map[string]json.RawMessage
	if json.Unmarshal(detBytes, &detMap) != nil || len(detMap) == 0 {
		return nil, nil
	}
	present := map[string]bool{}
	for k := range cur {
		present[strings.ToLower(k)] = true
	}
	skipBranchTemplate := hasTaskBranches(existingRaw)
	var added []string
	for k, v := range detMap {
		low := strings.ToLower(k)
		if low == "recommended_preset" || (skipBranchTemplate && low == "branch_template") {
			continue
		}
		if present[low] {
			continue
		}
		cur[k] = v
		added = append(added, k)
	}
	if len(added) == 0 {
		return nil, nil
	}
	sort.Strings(added)
	out, err := marshalJSONNoEscape(cur)
	if err != nil {
		return nil, nil
	}
	return json.RawMessage(out), added
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func marshalJSONNoEscapeIndent(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func compatible(key string, raw json.RawMessage) bool {
	if bytes.Equal(raw, []byte("null")) {
		return false
	}
	switch key {
	case "routine_checks":
		var checks []string
		if json.Unmarshal(raw, &checks) != nil {
			return false
		}
		for _, c := range checks {
			if strings.TrimSpace(c) == "" {
				return false
			}
		}
		return true
	case "timeout_seconds", "preview_ready_timeout":
		var seconds int
		return json.Unmarshal(raw, &seconds) == nil && seconds > 0
	case "preview_url", "preview_command":
		var s string
		return json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != ""
	case "packs":
		var packs []string
		if json.Unmarshal(raw, &packs) != nil {
			return false
		}
		_, err := core.NormalizePacks(packs, true)
		return err == nil
	case "fresh_builder_on_fix":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "auto", "always", "never":
			return true
		}
		return false
	case "fs_observation":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "workspace", "always", "off":
			return true
		}
		return false
	case "runtime":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "auto", "orca", "opencode", "codex", "claude", "manual":
			return true
		}
		return false
	case "runtime_models":
		var m map[string]core.RuntimeModelConfig
		if json.Unmarshal(raw, &m) != nil || m == nil {
			return false
		}
		for k := range m {
			if !core.ValidRole(k) {
				return false
			}
		}
		return true
	case "role_models":
		var m map[string][]core.RoleModelConfig
		if json.Unmarshal(raw, &m) != nil || m == nil {
			return false
		}
		for k, list := range m {
			if !core.ValidRole(k) || len(list) == 0 {
				return false
			}
			for _, item := range list {
				if strings.TrimSpace(item.Agent) == "" || strings.TrimSpace(item.Model) == "" {
					return false
				}
			}
		}
		return true
	case "config_version":
		var ver int
		return json.Unmarshal(raw, &ver) == nil && ver >= 0
	case "council":
		var probe map[string]json.RawMessage
		if json.Unmarshal(raw, &probe) != nil || probe == nil {
			return false
		}
		var cc core.CouncilConfig
		if json.Unmarshal(raw, &cc) != nil {
			return false
		}
		return cc.Validate() == nil
	case "git":
		var probe map[string]json.RawMessage
		if json.Unmarshal(raw, &probe) != nil || probe == nil {
			return false
		}
		var gitCfg core.GitConfig
		if json.Unmarshal(raw, &gitCfg) != nil {
			return false
		}
		return gitCfg.Validate() == nil
	case "auto":
		var probe map[string]json.RawMessage
		if json.Unmarshal(raw, &probe) != nil || probe == nil {
			return false
		}
		var autoCfg core.AutoConfig
		if json.Unmarshal(raw, &autoCfg) != nil {
			return false
		}
		return autoCfg.Validate() == nil
	}
	return false
}

func firstConfig(root string, paths ...string) (string, []byte, fs.FileMode, error) {
	for _, rel := range paths {
		if err := checkParentDirsInsideTarget(root, rel); err != nil {
			return "", nil, 0, err
		}
		path := filepath.Join(root, rel)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", nil, 0, err
		}
		if !info.Mode().IsRegular() {
			return "", nil, 0, fmt.Errorf("Ожидался обычный файл: %s", path)
		}
		data, err := os.ReadFile(path)
		return rel, data, info.Mode().Perm(), err
	}
	return "", nil, 0, nil
}
