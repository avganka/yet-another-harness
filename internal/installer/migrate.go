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

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/guardrails"
	"github.com/alexkalmuk/ai-harness/internal/templates"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

const maxReviewPerGroup = 200

var legacyConfigPaths = []string{
	".orca-gates.json",
	"docs/agent-workflow/gates.json",
	".orca-flow.json",
}

type MigrationOptions struct {
	Target, From, Profile, Apply  string
	ConfigOnly, Prompt, Workspace bool
}

// The report can be passed to an agent. Never include command bodies or config values.
type migrationReport struct {
	Target           string              `json:"target"`
	Source           string              `json:"source"`
	Profile          templates.Profile   `json:"profile,omitempty"`
	Workspace        bool                `json:"workspace,omitempty"`
	ConfigOnly       bool                `json:"config_only,omitempty"`
	Review           map[string][]string `json:"review"`
	NestedRepos      []string            `json:"nested_repos,omitempty"`
	NestedReposTotal int                 `json:"nested_repos_total,omitempty"`
	Missing          []string            `json:"missing_setup,omitempty"`
	Templates        []fileAction        `json:"templates,omitempty"`
	Conflicts        []string            `json:"conflicts,omitempty"`
	ConfigSource     string              `json:"config_source,omitempty"`
	ConfigTarget     string              `json:"config_target,omitempty"`
	AddFields        []string            `json:"add_fields,omitempty"`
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
	if opts.ConfigOnly && opts.Profile != "" {
		return fmt.Errorf("--config-only и --profile несовместимы")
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
	if !opts.ConfigOnly {
		profile, err := templates.ParseProfile(opts.Profile, r.Workspace)
		if err != nil {
			return err
		}
		r.Profile = profile
		plan, err = planTemplates(r.Target, profile)
		if err != nil {
			return err
		}
		for _, a := range plan.actions {
			if r.Source == r.Target && (a.Action == unchangedTemplate || a.Action == updateTemplate || a.Action == removeLegacy) {
				managed[a.Path] = true
			}
			if a.modifies() || a.Action == keepLegacy {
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
	change, err := r.configChange()
	if err != nil {
		return err
	}
	r.inspectMissing()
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
	case ".github", ".husky", ".githooks", "hooks", ".pre-commit-config.yaml", "lefthook.yml",
		".gitlab-ci.yml", "Makefile", "package.json", "Taskfile.yml", "justfile", "scripts":
		return "checks"
	case ".orca-gates.json", ".orca-flow.json", ".agent-flow.json", "workspace.json", ".gitmodules", "workflow", "workflows":
		return "workflow"
	case "docs", "adr", "adrs", "decisions", "architecture", "rfcs", "specs":
		return "docs"
	}
	if strings.Contains(strings.ToLower(name), "harness") {
		return "agents"
	}
	return ""
}

// inspectMissing records standard agent-flow setup items not yet configured in target.
// Never exposes file contents or config values.
func (r *migrationReport) inspectMissing() {
	var missing []string
	existsIn := func(root, rel string) bool {
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
		return err == nil && info.Mode().IsRegular()
	}
	exists := func(rel string) bool { return existsIn(r.Target, rel) }
	if !r.ConfigOnly && exists("AGENTS.md") {
		if data, err := os.ReadFile(filepath.Join(r.Target, "AGENTS.md")); err == nil {
			body := string(data)
			if !strings.Contains(body, "docs/agent-workflow/roles.md") || !strings.Contains(body, "role-orchestrator.md") {
				missing = append(missing, "agents_entrypoint")
			}
		}
	}
	if !exists("ARCHITECTURE.md") {
		missing = append(missing, "ARCHITECTURE.md")
	}
	if info, err := workspace.DetectRepoKind(r.Target, ""); err == nil && info.IsFrontend && !info.HasDesignDoc {
		missing = append(missing, "DESIGN.md")
	}
	workspaceHint := r.Workspace || exists(".gitmodules") || existsIn(r.Source, ".gitmodules") || len(r.NestedRepos) > 0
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
		if !r.ConfigOnly && !cfg.HasGitPolicy() {
			missing = append(missing, "git_policy")
		}
	}
	if !r.ConfigOnly {
		if isGit, installed := guardrails.HooksInstalledNoGit(r.Target); isGit && !installed {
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

func targetConfigHasKey(root, want string) bool {
	_, raw, _, err := firstConfig(root, ".agent-flow.json", "docs/agent-workflow/config.json")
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

// Preserve the active fallback in place. Creating a partial .agent-flow.json
// would silently shadow git policies, hooks and other existing settings.
func (r *migrationReport) configChange() (configEdit, error) {
	var edit configEdit
	sourceCandidates := append(append([]string(nil), legacyConfigPaths...), ".agent-flow.json", "docs/agent-workflow/config.json")
	src, raw, _, err := firstConfig(r.Source, sourceCandidates...)
	if err != nil {
		return edit, err
	}
	dst, existing, mode, err := firstConfig(r.Target, ".agent-flow.json", "docs/agent-workflow/config.json")
	if err != nil {
		return edit, err
	}
	edit.digest = core.BytesDigest(raw) + core.BytesDigest(existing)
	if existing != nil {
		if _, err := core.LoadGateConfig(r.Target); err != nil {
			return edit, err
		}
	}
	if src == "" || (r.Source == r.Target && src == dst) {
		return edit, nil
	}
	if dst == "" {
		dst = ".agent-flow.json"
		mode = 0o644
	}
	r.ConfigSource, r.ConfigTarget = src, dst
	edit.mode = mode
	var source map[string]json.RawMessage
	target := map[string]json.RawMessage{}
	additions := map[string]json.RawMessage{}
	if json.Unmarshal(raw, &source) != nil || source == nil {
		return edit, fmt.Errorf("%s: нужен объект JSON", src)
	}
	if existing != nil && (json.Unmarshal(existing, &target) != nil || target == nil) {
		return edit, fmt.Errorf("%s: нужен объект JSON", dst)
	}
	// encoding/json matches struct field names case-insensitively.
	present := map[string]bool{}
	for key := range target {
		present[strings.ToLower(key)] = true
	}
	for key, value := range source {
		if present[strings.ToLower(key)] {
			r.KeepFields = append(r.KeepFields, key)
			continue
		}
		if !compatible(key, value) {
			r.ManualFields = append(r.ManualFields, key)
			continue
		}
		r.AddFields = append(r.AddFields, key)
		additions[key] = value
	}
	sort.Strings(r.AddFields)
	sort.Strings(r.KeepFields)
	sort.Strings(r.ManualFields)
	if len(r.AddFields) > 0 {
		data, err := marshalJSONNoEscapeIndent(additions)
		if err != nil {
			return edit, err
		}
		// Keep the original keys, order, formatting and opaque extension data.
		if len(target) > 0 {
			body := bytes.TrimSpace(existing)
			prefix := bytes.TrimRight(body[:len(body)-1], " \t\n\r")
			data = bytes.Join([][]byte{prefix, data[1:]}, []byte(","))
		}
		edit.data = append(data, '\n')
	}
	return edit, nil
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
