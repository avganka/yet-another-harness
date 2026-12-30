package installer

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/guardrails"
	"yah/internal/workspace"
)

const (
	maxDetectedChecks   = 4
	maxDetectedServices = 20
	maxGitLogEntries    = 25
)

type migrationDetected struct {
	Runtime              string                            `json:"runtime,omitempty"`
	RoleModels           map[string][]core.RoleModelConfig `json:"role_models,omitempty"`
	Packs                []string                          `json:"packs,omitempty"`
	Languages            []string                          `json:"languages,omitempty"`
	PackageManager       string                            `json:"package_manager,omitempty"`
	UIStack              []string                          `json:"ui_stack,omitempty"`
	BrowserTools         []string                          `json:"browser_tools,omitempty"`
	RoutineChecks        []string                          `json:"routine_checks,omitempty"`
	TimeoutSeconds       int                               `json:"timeout_seconds,omitempty"`
	PreviewCommand       string                            `json:"preview_command,omitempty"`
	PreviewURL           string                            `json:"preview_url,omitempty"`
	PreviewTimeout       int                               `json:"preview_ready_timeout,omitempty"`
	FreshBuilder         string                            `json:"fresh_builder_on_fix,omitempty"`
	FSObservation        string                            `json:"fs_observation,omitempty"`
	Git                  *detectedGit                      `json:"git,omitempty"`
	LegacyGitHooks       bool                              `json:"legacy_git_hooks,omitempty"`
	LegacyCLI            []detectedLegacyCLI               `json:"legacy_cli,omitempty"`
	Connectors           []string                          `json:"connectors,omitempty"`
	HookCandidates       []HookCandidate                   `json:"hook_candidates,omitempty"`
	WorktreeIncludeHints []string                          `json:"worktree_include_hints,omitempty"`
	Services             []detectedService                 `json:"services,omitempty"`
	Signals              []string                          `json:"signals,omitempty"`
}

type detectedLegacyCLI struct {
	Path    string   `json:"path"`
	Markers []string `json:"markers"`
}

type detectedGit struct {
	DefaultBranch         string      `json:"default_branch,omitempty"`
	ProtectedBranches     []string    `json:"protected_branches,omitempty"`
	Remote                string      `json:"remote,omitempty"`
	FetchBeforeBranch     *bool       `json:"fetch_before_branch,omitempty"`
	BranchTemplate        string      `json:"branch_template,omitempty"`
	RecommendedPreset     string      `json:"recommended_preset,omitempty"`
	TicketPattern         string      `json:"ticket_pattern,omitempty"`
	RequireTicketInBranch bool        `json:"require_ticket_in_branch,omitempty"`
	RequireTicketInCommit bool        `json:"require_ticket_in_commit,omitempty"`
	CommitPreset          string      `json:"commit_preset,omitempty"`
	CommitExample         string      `json:"commit_example,omitempty"`
	SyncStrategy          string      `json:"sync_strategy,omitempty"`
	MergeStrategy         string      `json:"merge_strategy,omitempty"`
	FinishMode            string      `json:"finish_mode,omitempty"`
	PushPolicy            string      `json:"push_policy,omitempty"`
	CommitArtifacts       string      `json:"commit_artifacts,omitempty"`
	PR                    *detectedPR `json:"pr,omitempty"`
}

type detectedPR struct {
	Provider  string `json:"provider,omitempty"`
	Connector string `json:"connector,omitempty"`
}

// HookCandidate describes an existing hook/schema/linter config that can be wired into .yah.json hooks.
type HookCandidate struct {
	Source         string `json:"source"`
	SuggestedEvent string `json:"suggested_event"`
	Reason         string `json:"reason"`
}

type detectedService struct {
	Name           string   `json:"name"`
	Path           string   `json:"path"`
	DefaultBranch  string   `json:"default_branch,omitempty"`
	Kind           string   `json:"kind,omitempty"`
	Packs          []string `json:"packs,omitempty"`
	Languages      []string `json:"languages,omitempty"`
	RoutineChecks  []string `json:"routine_checks,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	PreviewCommand string   `json:"preview_command,omitempty"`
	PreviewURL     string   `json:"preview_url,omitempty"`
	PreviewTimeout int      `json:"preview_ready_timeout,omitempty"`
	HasYahConfig   bool     `json:"has_yah_config"`
	HasArchDoc     bool     `json:"has_architecture_md"`
	HasDesignDoc   bool     `json:"has_design_doc,omitempty"`
	LegacyConfigs  []string `json:"legacy_configs,omitempty"`
	LegacyGitHooks bool     `json:"legacy_git_hooks,omitempty"`
}

var (
	safeBranchNameRe    = regexp.MustCompile(`^[a-zA-Z0-9._/-]{1,64}$`)
	safeRemoteNameRe    = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,63}$`)
	safeSubdirNameRe    = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
	safeRepoNameRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	safeServicePathRe   = regexp.MustCompile(`^[a-zA-Z0-9._/~-]{1,200}$`)
	safeConnectorNameRe = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)
	safeAgentNameRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	safeModelIDRe       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$`)
	safeEffortRe        = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	pyRoleTupleRe       = regexp.MustCompile(`\(\s*["']([^"']+)["']\s*,\s*["']([^"']+)["']\s*,\s*(?:None|["']([^"']*)["'])\s*\)`)
)

func (r *migrationReport) detectProject(workspaceHint bool) {
	d := &migrationDetected{}
	isWS := r.Workspace || workspaceHint
	addSignal := func(s string) {
		if s != "" && !slices.Contains(d.Signals, s) {
			d.Signals = append(d.Signals, s)
		}
	}

	// 1. Runtime & legacy Python role_models (from active session env and legacy feature_role.py).
	// No hardcoded default models are injected — when absent, the user picks models during setup/migration.
	if !r.ConfigOnly {
		if rt, src := detectRuntimeFromEnv(); rt != "" {
			d.Runtime = rt
			addSignal("runtime: " + rt + " (" + src + ")")
		}
		d.FreshBuilder = "auto"
		d.FSObservation = "workspace"

		if parsedModels := extractLegacyPythonRoleModels(r.Source, r.Target); len(parsedModels) > 0 {
			d.RoleModels = parsedModels
			addSignal("role_models: extracted from docs/agent-workflow/feature_role.py")
		}
	}

	// 2. Project-local connectors (.yah/connectors/*.json).
	d.Connectors = detectProjectConnectors(r.Target)
	if len(d.Connectors) > 0 {
		addSignal("connectors: " + strings.Join(d.Connectors, ", "))
	}

	// 3. Legacy hooks check on target.
	if !r.ConfigOnly {
		if isGit, _, hasLegacy := guardrails.InspectHooksNoGit(r.Target); isGit && hasLegacy {
			d.LegacyGitHooks = true
			addSignal("git_hooks: legacy # orca-git-guardrail detected (will upgrade automatically via yah gates install-hooks)")
		}
	}

	// 4. Stack, packs, checks, preview.
	var wsServices []wsServiceRef
	if !isWS {
		stack := inspectStackDir(r.Target, true)
		customPacks := detectCustomPackNames(r.Target)
		if r.Source != r.Target {
			customPacks = core.MergePacks(customPacks, detectCustomPackNames(r.Source))
		}
		d.Packs = core.MergePacks(stack.packs, customPacks)
		d.Languages = stack.languages
		d.PackageManager = stack.packageManager
		d.UIStack = stack.uiStack
		d.BrowserTools = stack.browserTools
		d.RoutineChecks = stack.routineChecks
		d.TimeoutSeconds = stack.timeoutSeconds
		d.PreviewCommand = stack.previewCommand
		d.PreviewURL = stack.previewURL
		d.PreviewTimeout = stack.previewTimeout
		for _, sig := range stack.signals {
			addSignal(sig)
		}
		if len(d.Packs) > 0 {
			addSignal("packs: " + strings.Join(d.Packs, ", "))
		}
		if len(d.RoutineChecks) > 0 {
			addSignal("routine_checks: " + strings.Join(d.RoutineChecks, "; "))
		}
		if d.PreviewCommand != "" {
			addSignal("preview: " + d.PreviewCommand)
		}
	} else {
		// Workspace mode: inspect registered services (or nested repos) for rich context and git aggregation.
		wsServices = loadWorkspaceServicesNoGit(r.Target, r.NestedRepos)
		heavyAny := false
		for i, svc := range wsServices {
			if i >= maxDetectedServices {
				break
			}
			ds := inspectServiceForMigration(svc)
			d.Services = append(d.Services, ds)
			if ds.TimeoutSeconds > 120 {
				heavyAny = true
			}
		}
		if len(d.Services) > 0 {
			if heavyAny {
				d.TimeoutSeconds = 180
			} else {
				d.TimeoutSeconds = 120
			}
		}
	}

	// 5. Git policy detection (pure filesystem, no git subprocess).
	if !r.ConfigOnly {
		var servicePaths []string
		for _, svc := range wsServices {
			if svc.absPath != "" {
				servicePaths = append(servicePaths, svc.absPath)
			}
		}
		gitDet, gitSignals := detectGitPolicy(r.Target, isWS, servicePaths, d.Connectors)
		if gitDet != nil {
			d.Git = gitDet
			for _, sig := range gitSignals {
				addSignal(sig)
			}
		}
	}

	// 6. Hook candidates, legacy v0.1-v0.2 CLI calls & .worktreeinclude hints (only paths/allowlisted names, never file contents).
	d.HookCandidates = detectHookCandidates(r.Target, r.Source)
	d.LegacyCLI = detectLegacyCLICalls(r.Source, r.Review)
	if len(d.LegacyCLI) > 0 {
		addSignal("legacy_cli: обнаружены устаревшие вызовы yah v0.1-v0.2")
	}
	if !r.ConfigOnly && !fileExists(filepath.Join(r.Target, ".worktreeinclude")) {
		d.WorktreeIncludeHints = detectWorktreeIncludeHints(r.Target)
	}

	// 7. Workspace-specific warnings (redundant or conflicting default_branch in workspace.json).
	if workspace.IsWorkspace(r.Target) && workspaceConfigHasRedundantDefaultBranch(r.Target, d.Git) {
		r.Warnings = append(r.Warnings, "В workspace.json задан дублирующий default_branch. Единый источник правды — git.default_branch в .yah.json (наследуется сервисами, переопределяется в <service>/.yah.json при отличии); дублирующий default_branch из workspace.json можно убрать во избежание путаницы.")
	}

	// Only attach Detected if at least one meaningful signal/field was found.
	if hasAnyDetection(d) {
		r.Detected = d
	}
}

func hasAnyDetection(d *migrationDetected) bool {
	if d == nil {
		return false
	}
	return d.Runtime != "" || len(d.RoleModels) > 0 || len(d.Packs) > 0 || len(d.Languages) > 0 ||
		len(d.RoutineChecks) > 0 || d.PreviewCommand != "" || d.Git != nil ||
		d.LegacyGitHooks || len(d.LegacyCLI) > 0 || len(d.Connectors) > 0 || len(d.HookCandidates) > 0 ||
		len(d.WorktreeIncludeHints) > 0 || len(d.Services) > 0 || d.FreshBuilder != "" || d.FSObservation != ""
}

func detectRuntimeFromEnv() (string, string) {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("YAH_RUNTIME"))); v != "" {
		switch v {
		case "auto", "orca", "opencode", "codex", "claude", "manual":
			return v, "YAH_RUNTIME"
		}
	}
	if os.Getenv("ORCA_TERMINAL_HANDLE") != "" {
		return "orca", "ORCA_TERMINAL_HANDLE"
	}
	if os.Getenv("ORCA_CLI_COMMAND") != "" {
		return "orca", "ORCA_CLI_COMMAND"
	}
	if os.Getenv("OPENCODE") != "" || os.Getenv("OPENCODE_CLIENT") != "" {
		return "opencode", "OPENCODE"
	}
	if os.Getenv("CLAUDECODE") != "" {
		return "claude", "CLAUDECODE"
	}
	if os.Getenv("CODEX_THREAD_ID") != "" || os.Getenv("CODEX_SANDBOX") != "" {
		return "codex", "CODEX"
	}
	return "", ""
}

// extractLegacyPythonRoleModels parses the MODELS dict from legacy docs/agent-workflow/feature_role.py
// using strict identifier validation so untrusted strings/secrets can never leak into the report.
func extractLegacyPythonRoleModels(source, target string) map[string][]core.RoleModelConfig {
	roots := []string{source}
	if target != "" && target != source {
		roots = append(roots, target)
	}
	for _, root := range roots {
		rel := filepath.Join("docs", "agent-workflow", "feature_role.py")
		if err := checkParentDirsInsideTarget(root, rel); err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			continue
		}
		if parsed := parsePythonModelsDict(string(data)); len(parsed) > 0 {
			return parsed
		}
	}
	return nil
}

func parsePythonModelsDict(src string) map[string][]core.RoleModelConfig {
	idx := strings.Index(src, "MODELS = {")
	if idx < 0 {
		idx = strings.Index(src, "MODELS={")
	}
	if idx < 0 {
		return nil
	}
	braceStart := strings.IndexByte(src[idx:], '{')
	if braceStart < 0 {
		return nil
	}
	block := extractPythonBalanced(src[idx+braceStart:], '{', '}')
	if block == "" {
		return nil
	}

	out := map[string][]core.RoleModelConfig{}
	roles := []string{"researcher", "planner", "builder", "reviewer"}
	for _, roleName := range roles {
		section := extractPythonRoleSection(block, roleName)
		if section == "" {
			continue
		}
		matches := pyRoleTupleRe.FindAllStringSubmatch(section, -1)
		var list []core.RoleModelConfig
		for _, m := range matches {
			agent := strings.ToLower(strings.TrimSpace(m[1]))
			model := strings.TrimSpace(m[2])
			effort := strings.ToLower(strings.TrimSpace(m[3]))
			if !safeAgentNameRe.MatchString(agent) || !safeModelIDRe.MatchString(model) {
				continue
			}
			if effort != "" && !safeEffortRe.MatchString(effort) {
				effort = ""
			}
			list = append(list, core.RoleModelConfig{
				Agent:  agent,
				Model:  model,
				Effort: effort,
			})
		}
		if len(list) > 0 {
			out[roleName] = list
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// extractPythonBalanced extracts a balanced open..close delimiter block while respecting
// string literals and skipping Python '#' line comments (so apostrophes in comments don't break parsing).
func extractPythonBalanced(s string, open, closeCh byte) string {
	depth := 0
	inStr := byte(0)
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr != 0 {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == inStr {
				inStr = 0
			}
			continue
		}
		if ch == '#' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inStr = ch
			continue
		}
		if ch == open {
			depth++
		} else if ch == closeCh {
			depth--
			if depth == 0 {
				return s[:i+1]
			}
		}
	}
	return ""
}

func extractPythonRoleSection(block, roleName string) string {
	for _, quote := range []string{`"` + roleName + `"`, `'` + roleName + `'`} {
		pos := strings.Index(block, quote)
		if pos < 0 {
			continue
		}
		rest := block[pos+len(quote):]
		colon := strings.IndexByte(rest, ':')
		if colon < 0 {
			continue
		}
		rest = strings.TrimSpace(rest[colon+1:])
		if len(rest) == 0 {
			continue
		}
		switch rest[0] {
		case '(':
			return extractPythonBalanced(rest, '(', ')')
		case '[':
			return extractPythonBalanced(rest, '[', ']')
		}
	}
	return ""
}

func detectCustomPackNames(root string) []string {
	entries, err := os.ReadDir(filepath.Join(root, "docs", "agent-workflow", "packs"))
	if err != nil {
		return nil
	}
	var raw []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".md")
		if core.IsBuiltinPack(name) {
			continue
		}
		raw = append(raw, name)
	}
	norm, err := core.NormalizePacks(raw, false)
	if err != nil {
		return nil
	}
	return norm
}

func detectProjectConnectors(root string) []string {
	entries, err := os.ReadDir(filepath.Join(root, ".yah", "connectors"))
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		if safeConnectorNameRe.MatchString(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

type wsServiceRef struct {
	name          string
	relPath       string
	absPath       string
	defaultBranch string
	kind          string
}

// loadWorkspaceServicesNoGit reads registered services from workspace.json (or nestedRepos)
// without spawning git, validating every field before it can reach migrationReport.
func loadWorkspaceServicesNoGit(root string, nestedRepos []string) []wsServiceRef {
	var out []wsServiceRef
	rootYahBranch := ""
	if rootCfg, err := core.LoadGateConfig(root); err == nil && rootCfg.Git != nil {
		if b := strings.TrimSpace(rootCfg.Git.DefaultBranch); isSafeBranchName(b) {
			rootYahBranch = b
		}
	}

	cfgPath := filepath.Join(root, workspace.ConfigName)
	if data, err := os.ReadFile(cfgPath); err == nil {
		var raw map[string]any
		if json.Unmarshal(data, &raw) == nil && raw != nil {
			wsBranch := rootYahBranch
			if wsBranch == "" {
				if v, ok := raw["default_branch"].(string); ok && isSafeBranchName(strings.TrimSpace(v)) {
					wsBranch = strings.TrimSpace(v)
				}
			}
			if wsBranch == "" {
				wsBranch = "main"
			}
			if repos, ok := raw["repos"].(map[string]any); ok {
				names := make([]string, 0, len(repos))
				for name := range repos {
					names = append(names, name)
				}
				sort.Strings(names)
				for _, name := range names {
					if !safeRepoNameRe.MatchString(name) {
						continue
					}
					var pathStr, wsEntryBranch, kindRaw string
					switch entry := repos[name].(type) {
					case string:
						pathStr = entry
					case map[string]any:
						pathStr, _ = entry["path"].(string)
						wsEntryBranch, _ = entry["default_branch"].(string)
						kindRaw, _ = entry["kind"].(string)
					}
					pathStr = filepath.ToSlash(strings.TrimSpace(pathStr))
					if pathStr == "" || !safeServicePathRe.MatchString(pathStr) {
						continue
					}
					expanded := core.ExpandUser(pathStr)
					abs := expanded
					if !filepath.IsAbs(abs) {
						abs = filepath.Clean(filepath.Join(root, filepath.FromSlash(expanded)))
					}
					// Resolve branch using single-source-of-truth precedence:
					// <service>/.yah.json -> workspace.json entry -> root .yah.json -> workspace.json root -> "main".
					branch := ""
					if svcCfg, serr := core.LoadGateConfig(abs); serr == nil && svcCfg.Git != nil {
						if b := strings.TrimSpace(svcCfg.Git.DefaultBranch); isSafeBranchName(b) {
							branch = b
						}
					}
					if branch == "" && isSafeBranchName(strings.TrimSpace(wsEntryBranch)) {
						branch = strings.TrimSpace(wsEntryBranch)
					}
					if branch == "" {
						branch = wsBranch
					}
					validKind, _ := workspace.ValidateRepoKind(kindRaw)
					if validKind == "auto" {
						validKind = ""
					}
					out = append(out, wsServiceRef{
						name:          name,
						relPath:       pathStr,
						absPath:       abs,
						defaultBranch: branch,
						kind:          validKind,
					})
				}
				return out
			}
		}
	}
	for _, rel := range nestedRepos {
		name := strings.ToLower(filepath.Base(rel))
		if !safeRepoNameRe.MatchString(name) || !safeServicePathRe.MatchString(rel) {
			continue
		}
		abs := filepath.Clean(filepath.Join(root, filepath.FromSlash(rel)))
		out = append(out, wsServiceRef{
			name:    name,
			relPath: rel,
			absPath: abs,
		})
	}
	return out
}

func inspectServiceForMigration(svc wsServiceRef) detectedService {
	ds := detectedService{
		Name:          svc.name,
		Path:          svc.relPath,
		DefaultBranch: svc.defaultBranch,
		Kind:          svc.kind,
	}
	if !dirExists(svc.absPath) {
		return ds
	}
	if ds.DefaultBranch == "" {
		if g := inspectRepoGit(svc.absPath); g.isGit && isSafeBranchName(g.defaultBranch) {
			ds.DefaultBranch = g.defaultBranch
		}
	}
	stack := inspectStackDir(svc.absPath, false)
	ds.Packs = stack.packs
	ds.Languages = stack.languages
	ds.RoutineChecks = stack.routineChecks
	ds.TimeoutSeconds = stack.timeoutSeconds
	ds.PreviewCommand = stack.previewCommand
	ds.PreviewURL = stack.previewURL
	ds.PreviewTimeout = stack.previewTimeout
	if ds.Kind == "" {
		if info, err := workspace.DetectRepoKind(svc.absPath, ""); err == nil {
			ds.Kind = info.Kind
			ds.HasDesignDoc = info.HasDesignDoc
		}
	} else {
		ds.HasDesignDoc = fileExists(filepath.Join(svc.absPath, "DESIGN.md"))
	}
	ds.HasYahConfig = fileExists(filepath.Join(svc.absPath, ".yah.json")) || fileExists(filepath.Join(svc.absPath, "docs", "agent-workflow", "config.json"))
	ds.HasArchDoc = fileExists(filepath.Join(svc.absPath, "ARCHITECTURE.md"))
	ds.LegacyConfigs = findLegacyConfigs(svc.absPath)
	if isGit, _, hasLegacy := guardrails.InspectHooksNoGit(svc.absPath); isGit && hasLegacy {
		ds.LegacyGitHooks = true
	}
	return ds
}

func findLegacyConfigs(root string) []string {
	var found []string
	for _, rel := range legacyConfigPaths {
		if err := checkParentDirsInsideTarget(root, rel); err != nil {
			continue
		}
		if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel))); err == nil && info.Mode().IsRegular() {
			found = append(found, rel)
		}
	}
	return found
}

// workspaceConfigHasRedundantDefaultBranch reports whether workspace.json specifies a
// redundant/conflicting default_branch (top-level default_branch, or a service entry whose
// default_branch matches the workspace root branch or duplicates <service>/.yah.json).
func workspaceConfigHasRedundantDefaultBranch(root string, detGit *detectedGit) bool {
	data, err := os.ReadFile(filepath.Join(root, workspace.ConfigName))
	if err != nil {
		return false
	}
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil || raw == nil {
		return false
	}
	if v, _ := raw["default_branch"].(string); strings.TrimSpace(v) != "" {
		return true
	}
	rootBranch := ""
	if cfg, cerr := core.LoadGateConfig(root); cerr == nil && cfg.Git != nil {
		rootBranch = strings.TrimSpace(cfg.Git.DefaultBranch)
	}
	if rootBranch == "" && detGit != nil {
		rootBranch = strings.TrimSpace(detGit.DefaultBranch)
	}
	if rootBranch == "" {
		rootBranch = "main"
	}
	if repos, ok := raw["repos"].(map[string]any); ok {
		for _, item := range repos {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			entryBranch, _ := m["default_branch"].(string)
			entryBranch = strings.TrimSpace(entryBranch)
			if entryBranch == "" {
				continue
			}
			if entryBranch == rootBranch {
				return true
			}
			if pathStr, _ := m["path"].(string); strings.TrimSpace(pathStr) != "" {
				expanded := core.ExpandUser(pathStr)
				abs := expanded
				if !filepath.IsAbs(abs) {
					abs = filepath.Clean(filepath.Join(root, filepath.FromSlash(expanded)))
				}
				if svcCfg, serr := core.LoadGateConfig(abs); serr == nil && svcCfg.Git != nil && strings.TrimSpace(svcCfg.Git.DefaultBranch) != "" {
					return true
				}
			}
		}
	}
	return false
}

// detectWorktreeIncludeHints checks for common local-dev untracked files (names only, never contents)
// that should be listed in .worktreeinclude so feature worktrees work immediately.
func detectWorktreeIncludeHints(root string) []string {
	candidates := []string{
		".env", ".env.local", ".env.development", ".env.development.local",
		".npmrc", "local.properties", ".dev.vars",
	}
	var found []string
	for _, name := range candidates {
		if fileExists(filepath.Join(root, name)) {
			found = append(found, name)
		}
	}
	return found
}

// buildAgentAnalyzeChecklist generates concrete analysis tasks for everything static
// detection could not determine automatically, guiding the agent to produce a complete
// .yah.json and companion project files.
func buildAgentAnalyzeChecklist(r *migrationReport, isWS bool) []string {
	var tasks []string
	cfg, _ := core.LoadGateConfig(r.Target)
	d := r.Detected

	if !isWS && !cfg.HasRoutineChecks && (d == nil || len(d.RoutineChecks) == 0) {
		tasks = append(tasks, "routine_checks: не определены статически — изучи CI (.github/workflows, .gitlab-ci.yml), Makefile/scripts и README, подбери 1–2 быстрые команды (typecheck/lint/unit-тесты), проверь их запуском и калибруй timeout_seconds")
	} else if !isWS && d != nil && len(d.RoutineChecks) > 0 {
		tasks = append(tasks, "routine_checks: проверь запуском автоопределённые команды и дополни/уточни их по CI и README")
	}

	if !isWS && !cfg.HasPacks {
		if d == nil || len(d.Packs) == 0 {
			tasks = append(tasks, "packs: проверь, подходят ли встроенные паки (android, backend, devops, frontend, ios) или нужен свой доменный пак в docs/agent-workflow/packs/<name>.md")
		} else {
			tasks = append(tasks, "packs: проверь, нужен ли дополнительно кастомный доменный пак проекта в docs/agent-workflow/packs/<name>.md помимо автоопределённых")
		}
	}

	if !r.ConfigOnly {
		hasBranches := cfg.Git != nil && len(cfg.Git.Branches) > 0
		if !hasBranches && r.ConfigSource != "" {
			if srcData, serr := os.ReadFile(filepath.Join(r.Source, filepath.FromSlash(r.ConfigSource))); serr == nil {
				var srcObj map[string]json.RawMessage
				if json.Unmarshal(srcData, &srcObj) == nil {
					for k, rawGit := range srcObj {
						if strings.EqualFold(k, "git") && hasTaskBranches(rawGit) {
							hasBranches = true
							break
						}
					}
				}
			}
		}
		if d != nil && d.Git != nil && d.Git.RecommendedPreset != "" && d.Git.RecommendedPreset != "trunk" && !hasBranches {
			tasks = append(tasks, "git.branches: обнаружен пресет "+d.Git.RecommendedPreset+" — предложи схему веток (yah install --git-flow "+d.Git.RecommendedPreset+" или yah info git) вместо плоского branch_template")
		}
		if d == nil || d.Git == nil || d.Git.CommitPreset == "" {
			if cfg.Git == nil || (cfg.Git.CommitPreset == "" && cfg.Git.CommitPattern == "") {
				tasks = append(tasks, "git.commit_preset / commit_pattern / commit_example: проанализируй git log -n 30 --format=%s, CONTRIBUTING.md и commit-msg хуки и зафиксируй формат коммитов")
			}
		}
		if d == nil || d.Git == nil || d.Git.TicketPattern == "" {
			if cfg.Git == nil || cfg.Git.TicketPattern == "" {
				tasks = append(tasks, "git.ticket_pattern / branch_template / branch_pattern: проверь git branch -a, PR/MR-шаблоны и документацию — используются ли тикеты (например PROJ-123) и кастомные префиксы веток")
			}
		}
		if d != nil && d.Git != nil && d.Git.PR != nil && d.Git.PR.Provider != "" {
			tasks = append(tasks, "git.finish_mode / push_policy / pr: обнаружен провайдер "+d.Git.PR.Provider+" — проверь yah ext list и уточни с пользователем local-merge vs pr (connector, title_template, draft, squash, delete_branch, labels, reviewers)")
		}
		if cfg.Git == nil || cfg.Git.RulesNote == "" {
			tasks = append(tasks, "git.rules_note / protected_branches / merge_message_template: проверь CONTRIBUTING.md, README и CI — зафиксируй ключевые правила релизов и GitFlow")
		}
		if !targetConfigHasKey(r.Target, "role_models") && !targetConfigHasKey(r.Target, "runtime_models") && (d == nil || len(d.RoleModels) == 0) {
			tasks = append(tasks, "role_models / runtime_models: встроенных дефолтов моделей нет — выполни yah info models --runtime ..., покажи пользователю доступных агентов/моделей и согласуй выбор для researcher, planner, builder и reviewer в .yah.json")
		} else if d != nil && len(d.RoleModels) > 0 && !targetConfigHasKey(r.Target, "role_models") {
			tasks = append(tasks, "role_models: сверь перенесённые из feature_role.py агенты/модели с yah info models --runtime orca и пожеланиями пользователя")
		}
		if d != nil && len(d.HookCandidates) > 0 && len(cfg.Hooks) == 0 {
			tasks = append(tasks, "hooks: изучи detected.hook_candidates (существующие хуки/CI/контракты) и предложи проектные shell-хуки в scripts/yah/ для .yah.json")
		}
		if !fileExists(filepath.Join(r.Target, ".worktreeinclude")) {
			if d != nil && len(d.WorktreeIncludeHints) > 0 {
				tasks = append(tasks, ".worktreeinclude: найдены локальные файлы ("+strings.Join(d.WorktreeIncludeHints, ", ")+") — предложи создать .worktreeinclude для автоматического переноса в worktree фич")
			} else {
				tasks = append(tasks, ".worktreeinclude: проверь .gitignore на локальные конфиги (.env.local и т.п.), которые нужны в worktree")
			}
		}
	}

	if isWS && d != nil && len(d.Services) > 0 {
		tasks = append(tasks, "workspace.json & сервисы: заполни в workspace.json метаданные сервисов (kind, domain, summary, tags, depends_on по реальным связям/импортам/compose), убери лишний default_branch из workspace.json и донастрой <service>/.yah.json (packs, routine_checks, preview_*, и git.default_branch только если ветка сервиса отличается от корневого .yah.json), ARCHITECTURE.md и DESIGN.md")
	}

	if len(r.LegacyConfigs) > 0 {
		tasks = append(tasks, "legacy_configs: согласуй удаление устаревших конфигов ("+strings.Join(r.LegacyConfigs, ", ")+") после проверки .yah.json командой yah gates check")
	}

	if d != nil && len(d.LegacyCLI) > 0 {
		paths := make([]string, 0, len(d.LegacyCLI))
		for _, item := range d.LegacyCLI {
			paths = append(paths, item.Path)
		}
		tasks = append(tasks, "legacy_cli: в "+strings.Join(paths, ", ")+" найдены устаревшие вызовы v0.1-v0.2 — замени yah setup -> yah install, yah runtime|models|config -> yah info runtime|models|config|git, yah secrets -> yah ext secrets, yah slop-check -> yah gates slop и убери --profile")
	}

	if !r.ConfigOnly {
		if !targetConfigHasKey(r.Target, "council") && !slices.Contains(r.AddFields, "council") {
			tasks = append(tasks, "council: проверь установленные CLI (claude, codex, agy, opencode) и при необходимости настрой независимый совет в .yah.json (council.members, council.timeout_seconds) для yah council")
		}

		if agentsData, err := os.ReadFile(filepath.Join(r.Target, "AGENTS.md")); err == nil {
			body := string(agentsData)
			if !strings.Contains(body, "critical-thinking") && !strings.Contains(body, "$council") {
				tasks = append(tasks, "AGENTS.md (critical-thinking / $council): добавь ссылку на critical-thinking.md (или yah doc critical-thinking) и упоминание $council для сложных решений и ревью")
			}
		} else if embeddedDocs(r.Target) {
			tasks = append(tasks, "AGENTS.md (critical-thinking / $council): при создании точки входа добавь ссылки на yah doc critical-thinking и $council")
		}

		if !fileExists(filepath.Join(r.Target, ".yah", "slop.json")) {
			tasks = append(tasks, ".yah/slop.json: проверь правила анти-слопа через yah gates slop rules и при необходимости зафиксируй проектные правила через yah gates slop learn")
		}

		if !targetConfigHasKey(r.Target, "embedded_docs") && !slices.Contains(r.AddFields, "embedded_docs") && !embeddedDocs(r.Target) {
			tasks = append(tasks, "embedded_docs: при желании не хранить копии docs/agent-workflow/ и .agents/skills/ в репозитории можно включить \"embedded_docs\": true в .yah.json и читать инструкции через yah doc <name>")
		}
	}

	return tasks
}

type legacyCLIRule struct {
	re     *regexp.Regexp
	marker string
}

var legacyCLIRules = []legacyCLIRule{
	{re: regexp.MustCompile(`\byah\s+setup\b`), marker: "yah setup -> yah install"},
	{re: regexp.MustCompile(`\byah\s+runtime\b`), marker: "yah runtime -> yah info runtime"},
	{re: regexp.MustCompile(`\byah\s+models\b`), marker: "yah models -> yah info models"},
	{re: regexp.MustCompile(`\byah\s+config\b`), marker: "yah config -> yah info config"},
	{re: regexp.MustCompile(`\byah\s+secrets\b`), marker: "yah secrets -> yah ext secrets"},
	{re: regexp.MustCompile(`\byah\s+slop-check\b`), marker: "yah slop-check -> yah gates slop"},
	{re: regexp.MustCompile(`\byah\b[^\n]*--profile\b`), marker: "--profile (removed in v0.3.0)"},
}

func detectLegacyCLICalls(source string, review map[string][]string) []detectedLegacyCLI {
	seen := map[string]bool{}
	var candidates []string
	for _, group := range []string{"instructions", "agents", "checks", "workflow", "docs"} {
		for _, rel := range review[group] {
			if strings.HasPrefix(rel, "... (+") || seen[rel] {
				continue
			}
			if strings.HasPrefix(rel, "docs/agent-workflow/") && rel != "docs/agent-workflow/config.json" {
				continue
			}
			seen[rel] = true
			candidates = append(candidates, rel)
		}
	}
	sort.Strings(candidates)
	var out []detectedLegacyCLI
	for _, rel := range candidates {
		if err := checkParentDirsInsideTarget(source, rel); err != nil {
			continue
		}
		full := filepath.Join(source, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 256*1024 {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			continue
		}
		text := string(data)
		var markers []string
		for _, rule := range legacyCLIRules {
			if rule.re.MatchString(text) {
				markers = append(markers, rule.marker)
			}
		}
		if len(markers) > 0 {
			out = append(out, detectedLegacyCLI{Path: rel, Markers: markers})
		}
	}
	return out
}

func isSafeBranchName(name string) bool {
	return name != "" && safeBranchNameRe.MatchString(name) && !strings.Contains(name, "..")
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func hasGlobFile(dir, pattern string) bool {
	matches, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		return false
	}
	for _, m := range matches {
		if fileExists(m) {
			return true
		}
	}
	return false
}
