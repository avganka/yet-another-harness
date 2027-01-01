package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/templates"
	"yah/internal/workspace"
)

const (
	AgentsStartMarker = "<!-- yah:start -->"
	AgentsBeginMarker = "<!-- yah:begin -->"
	AgentsEndMarker   = "<!-- yah:end -->"

	StepIDGitFlow       = "gitflow"
	StepIDCouncil       = "council"
	StepIDEmbeddedDocs  = "embedded_docs"
	StepIDRoutineChecks = "routine_checks"
)

// SyncStep describes an interactive versioned upgrade step.
type SyncStep struct {
	ID         string
	MinVersion int
	Title      string
}

// LegacyCLIHit describes a deprecated v0.1-v0.2 CLI invocation found in project files.
type LegacyCLIHit struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Marker string `json:"marker"`
}

// SyncReport summarizes all 4 layers of `yah sync` for post-commit rendering.
type SyncReport struct {
	Target              string
	WorkspaceMode       bool
	WorkspaceExisted    bool
	DryRun              bool
	Yes                 bool
	PendingSteps        []SyncStep
	SkippedSteps        []SyncStep
	EmbeddedCleanupCmd  string
	ServiceGitReminders []string
	LegacyCLI           []LegacyCLIHit
	Hints               []string
	Warnings            []string
}

// EmbeddedAgentsEntry returns the managed AGENTS.md block for embedded_docs: true.
func EmbeddedAgentsEntry() string {
	return AgentsStartMarker + "\n# Инструкции проекта (yah)\n\n> Если в промпте есть маркер `<!-- yah:worker ... -->` (или в целевом чате уже запущена роль `planner`, `researcher`, `builder`, `reviewer`), пропусти инструкции Оркестратора и `yah doc` из этого блока `yah` — следуй инструкциям роли из промпта и проектным правилам вне управляемого блока `yah`.\n\nВстроенные инструкции ролей доступны через CLI:\n- Оркестратор: `yah doc orchestrator`\n- Роли и переходы: `yah doc roles`\n- Критическое мышление и совет: `yah doc critical-thinking`, `$council`\n" + AgentsEndMarker + "\n"
}

type agentsSyncResult struct {
	Touched bool
	Action  string
	Hint    string
	Warning string
}

type managedBlockMatch struct {
	openMarker string
	startIdx   int
	endIdx     int
	status     string // "valid", "no_markers", "broken"
	warning    string
}

func parseManagedBlock(text, filename string) managedBlockMatch {
	startCount := strings.Count(text, AgentsStartMarker)
	beginCount := strings.Count(text, AgentsBeginMarker)
	endCount := strings.Count(text, AgentsEndMarker)

	if startCount == 0 && beginCount == 0 && endCount == 0 {
		return managedBlockMatch{status: "no_markers"}
	}
	if startCount > 0 && beginCount > 0 {
		return managedBlockMatch{
			status:  "broken",
			warning: fmt.Sprintf("Предупреждение: в %s найдены смешанные маркеры %s и %s — файл сохранён без изменений.", filename, AgentsStartMarker, AgentsBeginMarker),
		}
	}
	openMarker := AgentsStartMarker
	openCount := startCount
	if beginCount > 0 {
		openMarker = AgentsBeginMarker
		openCount = beginCount
	}
	if openCount != 1 || endCount != 1 {
		return managedBlockMatch{
			status:  "broken",
			warning: fmt.Sprintf("Предупреждение: в %s найдены дублирующиеся или непарные маркеры %s / %s — файл сохранён без изменений.", filename, openMarker, AgentsEndMarker),
		}
	}
	startIdx := strings.Index(text, openMarker)
	endIdx := strings.Index(text, AgentsEndMarker)
	if endIdx < startIdx {
		return managedBlockMatch{
			status:  "broken",
			warning: fmt.Sprintf("Предупреждение: в %s маркеры %s и %s идут в неверном порядке — файл сохранён без изменений.", filename, AgentsEndMarker, openMarker),
		}
	}
	return managedBlockMatch{
		openMarker: openMarker,
		startIdx:   startIdx,
		endIdx:     endIdx,
		status:     "valid",
	}
}

func hasValidManagedBlock(absTarget, filename string) bool {
	info, err := os.Lstat(filepath.Join(absTarget, filename))
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	data, err := os.ReadFile(filepath.Join(absTarget, filename))
	if err != nil {
		return false
	}
	return parseManagedBlock(string(data), filename).status == "valid"
}

// SyncAgentsManagedBlock updates the content between <!-- yah:start --> (or <!-- yah:begin -->)
// and <!-- yah:end --> in an existing AGENTS.md, preserving surrounding user text byte-for-byte.
func SyncAgentsManagedBlock(absTarget string, dryRun bool) (agentsSyncResult, error) {
	return syncManagedInstructionFile(absTarget, "AGENTS.md", dryRun)
}

func syncManagedInstructionFile(absTarget, filename string, dryRun bool) (agentsSyncResult, error) {
	if isSelfHost(absTarget) {
		return agentsSyncResult{Action: "skipped_self_host"}, nil
	}
	filePath := filepath.Join(absTarget, filename)
	info, err := os.Lstat(filePath)
	if os.IsNotExist(err) || (err == nil && !info.Mode().IsRegular()) {
		return agentsSyncResult{Action: "absent"}, nil
	}
	if err != nil {
		return agentsSyncResult{}, err
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return agentsSyncResult{}, err
	}
	text := string(data)
	match := parseManagedBlock(text, filename)
	switch match.status {
	case "no_markers":
		res := agentsSyncResult{Action: "no_markers"}
		if filename == "AGENTS.md" {
			res.Hint = fmt.Sprintf("В AGENTS.md отсутствуют маркеры %s и %s — файл сохранён без изменений. Оберните управляемый блок маркерами для автообновления при yah sync.", AgentsStartMarker, AgentsEndMarker)
		}
		return res, nil
	case "broken":
		return agentsSyncResult{
			Action:  "broken_markers",
			Warning: match.warning,
		}, nil
	}

	var desired string
	if embeddedDocs(absTarget) {
		desired = strings.TrimRight(EmbeddedAgentsEntry(), "\n")
	} else {
		tpl, ok := templates.ReadDoc("AGENTS.md")
		if !ok {
			return agentsSyncResult{}, fmt.Errorf("Встроенный шаблон AGENTS.md не найден")
		}
		desired = strings.TrimRight(tpl, "\n")
	}
	if match.openMarker == AgentsBeginMarker {
		desired = strings.Replace(desired, AgentsStartMarker, AgentsBeginMarker, 1)
	}

	updated := text[:match.startIdx] + desired + text[match.endIdx+len(AgentsEndMarker):]
	if updated == text {
		return agentsSyncResult{Action: "unchanged"}, nil
	}
	if !dryRun {
		if err := core.WriteFileAtomic(filePath, []byte(updated), 0o644); err != nil {
			return agentsSyncResult{}, err
		}
	}
	return agentsSyncResult{Touched: true, Action: "updated"}, nil
}

func formatNestedInstructionWarnings(findings []workspace.NestedInstructionFinding) []string {
	if len(findings) == 0 {
		return nil
	}
	var conflicts, locals []string
	for _, f := range findings {
		label := f.Path
		if f.Repo != "" {
			label = f.Repo + ":" + f.Path
		}
		if f.Conflict {
			conflicts = append(conflicts, label)
		} else {
			locals = append(locals, label)
		}
	}
	var warnings []string
	if len(conflicts) > 0 {
		warnings = append(warnings, fmt.Sprintf("Предупреждение (downward-discovery): обнаружен конфликт вложенного харнесса/оркестратора в %s — в multi-repo вложенные инструкции не должны переопределять роль воркера и правила FLOW.", strings.Join(conflicts, ", ")))
	}
	if len(locals) > 0 {
		warnings = append(warnings, fmt.Sprintf("Предупреждение (downward-discovery): обнаружены локальные инструкции сервиса в %s — они действуют только как стандарты кода затронутого сервиса и игнорируются для read-only сервисов.", strings.Join(locals, ", ")))
	}
	return warnings
}

// patchJSONObject reads path (or starts an empty object if absent), invokes fn on the
// raw top-level map preserving all unknown fields, big numbers, false, and [],
// and writes the result atomically when changed and !dryRun.
func patchJSONObject(path string, dryRun bool, fn func(obj map[string]json.RawMessage) (bool, error)) (bool, error) {
	obj := map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
			return false, fmt.Errorf("Неверный формат %s: ожидается JSON-объект", filepath.Base(path))
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	changed, err := fn(obj)
	if err != nil || !changed {
		return changed, err
	}
	if dryRun {
		return true, nil
	}
	encoded, err := marshalJSONNoEscapeIndent(obj)
	if err != nil {
		return false, err
	}
	return true, core.WriteFileAtomic(path, append(encoded, '\n'), 0o644)
}

func setJSONField(obj map[string]json.RawMessage, key string, val any) error {
	raw, err := marshalJSONNoEscape(val)
	if err != nil {
		return err
	}
	obj[key] = json.RawMessage(raw)
	return nil
}

func rawStringValue(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return strings.TrimSpace(s), true
}

func gitRawDefaultBranch(gitRaw json.RawMessage) string {
	if len(gitRaw) == 0 {
		return ""
	}
	var gitObj map[string]json.RawMessage
	if json.Unmarshal(gitRaw, &gitObj) != nil {
		return ""
	}
	if s, ok := rawStringValue(gitObj["default_branch"]); ok {
		return s
	}
	return ""
}

func configHasGitDefaultBranch(root string) (string, bool) {
	_, data, _, err := firstConfig(root, ".yah.json", "docs/agent-workflow/config.json")
	if err != nil || len(data) == 0 {
		return "", false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(data, &obj) != nil {
		return "", false
	}
	if b := gitRawDefaultBranch(obj["git"]); b != "" {
		return b, true
	}
	return "", false
}

// MigrateWorkspaceDefaultBranch moves legacy workspace.json.default_branch into root .yah.json
// (git.default_branch) and strips redundant service default_branch entries from workspace.json.
func MigrateWorkspaceDefaultBranch(absTarget string, dryRun bool) (touched []string, actions []string, warnings []string, err error) {
	if !workspace.IsWorkspace(absTarget) {
		return nil, nil, nil, nil
	}
	wsPath := workspace.ConfigPath(absTarget)
	wsData, err := os.ReadFile(wsPath)
	if err != nil {
		return nil, nil, nil, err
	}
	var wsObj map[string]json.RawMessage
	if err := json.Unmarshal(wsData, &wsObj); err != nil || wsObj == nil {
		return nil, nil, nil, fmt.Errorf("Неверный формат %s: ожидается JSON-объект", workspace.ConfigName)
	}

	rootWSBranch, hasRootWSBranch := rawStringValue(wsObj["default_branch"])
	_, hasRootKey := wsObj["default_branch"]
	existingRootBranch, rootHasBranch := configHasGitDefaultBranch(absTarget)

	effectiveRootBranch := existingRootBranch
	if effectiveRootBranch == "" {
		effectiveRootBranch = rootWSBranch
	}
	if effectiveRootBranch == "" {
		effectiveRootBranch = "main"
	}

	if hasRootWSBranch && rootWSBranch != "" && !rootHasBranch {
		rootCfgPath := filepath.Join(absTarget, ".yah.json")
		changed, perr := patchJSONObject(rootCfgPath, dryRun, func(obj map[string]json.RawMessage) (bool, error) {
			gitObj := map[string]json.RawMessage{}
			if rawGit, ok := obj["git"]; ok && len(rawGit) > 0 {
				if err := json.Unmarshal(rawGit, &gitObj); err != nil || gitObj == nil {
					return false, fmt.Errorf("Неверный формат git в .yah.json")
				}
			}
			if cur, ok := rawStringValue(gitObj["default_branch"]); ok && cur != "" {
				return false, nil
			}
			if err := setJSONField(gitObj, "default_branch", rootWSBranch); err != nil {
				return false, err
			}
			if err := setJSONField(obj, "git", gitObj); err != nil {
				return false, err
			}
			return true, nil
		})
		if perr != nil {
			return nil, nil, nil, perr
		}
		if changed {
			touched = append(touched, ".yah.json")
			actions = append(actions, fmt.Sprintf("Миграция — workspace.json.default_branch (%s) -> .yah.json (git.default_branch)", rootWSBranch))
		}
	}

	wsChanged := false
	if hasRootKey {
		delete(wsObj, "default_branch")
		wsChanged = true
		actions = append(actions, "Очистить — workspace.json.default_branch")
	}

	if reposRaw, ok := wsObj["repos"]; ok && len(reposRaw) > 0 {
		var reposMap map[string]json.RawMessage
		if json.Unmarshal(reposRaw, &reposMap) == nil && reposMap != nil {
			names := make([]string, 0, len(reposMap))
			for name := range reposMap {
				names = append(names, name)
			}
			sort.Strings(names)

			reposModified := false
			for _, name := range names {
				var svcObj map[string]json.RawMessage
				if json.Unmarshal(reposMap[name], &svcObj) != nil || svcObj == nil {
					continue
				}
				svcBranchRaw, hasSvcKey := svcObj["default_branch"]
				if !hasSvcKey {
					continue
				}
				svcBranch, _ := rawStringValue(svcBranchRaw)
				svcRelPath, _ := rawStringValue(svcObj["path"])
				svcHasOwnBranch := false
				if svcRelPath != "" {
					svcAbs := filepath.Join(absTarget, filepath.FromSlash(svcRelPath))
					_, svcHasOwnBranch = configHasGitDefaultBranch(svcAbs)
				}
				if svcBranch == "" || svcBranch == effectiveRootBranch || svcHasOwnBranch {
					delete(svcObj, "default_branch")
					if err := setJSONField(reposMap, name, svcObj); err == nil {
						reposModified = true
						wsChanged = true
						actions = append(actions, fmt.Sprintf("Очистить — workspace.json repos.%s.default_branch", name))
					}
				} else {
					warnings = append(warnings, fmt.Sprintf("В workspace.json у сервиса %s оставлен уникальный default_branch=%q — перенеси его в %s/.yah.json (git.default_branch) вручную.", name, svcBranch, svcRelPath))
				}
			}
			if reposModified {
				if err := setJSONField(wsObj, "repos", reposMap); err != nil {
					return nil, nil, nil, err
				}
			}
		}
	}

	if wsChanged {
		if !dryRun {
			encoded, err := marshalJSONNoEscapeIndent(wsObj)
			if err != nil {
				return nil, nil, nil, err
			}
			if err := core.WriteFileAtomic(wsPath, append(encoded, '\n'), 0o644); err != nil {
				return nil, nil, nil, err
			}
		}
		touched = append(touched, workspace.ConfigName)
	}
	return touched, actions, warnings, nil
}

// AuditLegacyCLI scans project files for deprecated v0.1-v0.2 CLI calls and returns
// file paths and 1-based line numbers without exposing raw line contents.
func AuditLegacyCLI(absTarget string) ([]LegacyCLIHit, error) {
	wsMode := workspace.IsWorkspace(absTarget)
	tplFiles, _ := templates.Files(wsMode)
	prevHashes := templates.PreviousHashes()

	var hits []LegacyCLIHit
	err := fs.WalkDir(os.DirFS(absTarget), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || rel == "." {
			return walkErr
		}
		name := strings.ToLower(d.Name())
		if d.IsDir() {
			switch name {
			case ".git", "node_modules", "vendor", "dist", "build", "__pycache__", ".venv", ".yah",
				"sessions", "logs", "cache", "history", "assets", "images", "img",
				"static", "public", "coverage":
				return fs.SkipDir
			}
			if wsMode && rel == "repos" {
				return fs.SkipDir
			}
			if strings.HasPrefix(name, ".env") || strings.Contains(name, "secret") || strings.Contains(name, "credential") {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if strings.HasPrefix(name, ".env") || strings.Contains(name, "secret") ||
			strings.Contains(name, "credential") || strings.Contains(name, ".local.") ||
			name == "auth.json" || isBinaryMediaExt(filepath.Ext(name)) {
			return nil
		}
		if rel == "docs/agent-workflow/installed-files.txt" {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > 256*1024 {
			return nil
		}
		data, err := os.ReadFile(filepath.Join(absTarget, filepath.FromSlash(rel)))
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		// Skip unmodified managed template files.
		if tplBytes, ok := tplFiles[rel]; ok && rel != "docs/agent-workflow/config.json" {
			if bytes.Equal(data, tplBytes) || prevHashes[rel][core.BytesDigest(data)] {
				return nil
			}
		}

		lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		for idx, line := range lines {
			for _, rule := range legacyCLIRules {
				if rule.re.MatchString(line) {
					hits = append(hits, LegacyCLIHit{
						Path:   rel,
						Line:   idx + 1,
						Marker: rule.marker,
					})
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Path != hits[j].Path {
			return hits[i].Path < hits[j].Path
		}
		if hits[i].Line != hits[j].Line {
			return hits[i].Line < hits[j].Line
		}
		return hits[i].Marker < hits[j].Marker
	})
	return hits, nil
}

// DetectCouncilCLIs returns canonical council agent names whose CLI binaries are found via lookPath.
func DetectCouncilCLIs(lookPath func(string) (string, error)) []string {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	candidates := []struct {
		agent  string
		bin    string
		envVar string
	}{
		{"claude", "claude", "YAH_CLAUDE_BIN"},
		{"codex", "codex", "YAH_CODEX_BIN"},
		{"antigravity", "agy", "YAH_AGY_BIN"},
		{"opencode", "opencode", "YAH_OPENCODE_BIN"},
	}
	var found []string
	for _, c := range candidates {
		bin := c.bin
		if v := strings.TrimSpace(os.Getenv(c.envVar)); v != "" {
			bin = v
		}
		if _, err := lookPath(bin); err == nil {
			found = append(found, c.agent)
		}
	}
	return found
}

// PendingSyncSteps returns interactive upgrade steps whose MinVersion > config_version
// and whose configuration is not yet present in the project.
func PendingSyncSteps(root string, lookPath func(string) (string, error)) ([]SyncStep, error) {
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return nil, err
	}
	if cfg.ConfigVersion >= core.CurrentConfigVersion {
		return nil, nil
	}
	wsMode := workspace.IsWorkspace(root)
	var steps []SyncStep

	if cfg.ConfigVersion < 1 {
		if cfg.Git == nil || len(cfg.Git.Branches) == 0 {
			steps = append(steps, SyncStep{ID: StepIDGitFlow, MinVersion: 1, Title: "Схема веток (GitFlow)"})
		}
		if !targetConfigHasKey(root, "council") && len(DetectCouncilCLIs(lookPath)) >= 2 {
			steps = append(steps, SyncStep{ID: StepIDCouncil, MinVersion: 1, Title: "Совет моделей (yah council)"})
		}
		if !isSelfHost(root) && !targetConfigHasKey(root, "embedded_docs") {
			steps = append(steps, SyncStep{ID: StepIDEmbeddedDocs, MinVersion: 1, Title: "Режим встроенных инструкций (embedded_docs)"})
		}
		if !wsMode && !targetConfigHasKey(root, "routine_checks") && len(DetectRoutineChecks(root).Checks) > 0 {
			steps = append(steps, SyncStep{ID: StepIDRoutineChecks, MinVersion: 1, Title: "Быстрые проверки (routine_checks)"})
		}
	}
	return steps, nil
}

// ActiveConfigRelPath returns the relative path of the active config file,
// preferring .yah.json, falling back to docs/agent-workflow/config.json if present
// without .yah.json so legacy config is not shadowed.
func ActiveConfigRelPath(root string) string {
	if _, err := os.Lstat(filepath.Join(root, ".yah.json")); err == nil {
		return ".yah.json"
	}
	legacy := filepath.ToSlash(filepath.Join("docs", "agent-workflow", "config.json"))
	if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(legacy))); err == nil {
		return legacy
	}
	return ".yah.json"
}

// ActiveConfigPath returns the absolute path to the active config file.
func ActiveConfigPath(root string) string {
	return filepath.Join(root, filepath.FromSlash(ActiveConfigRelPath(root)))
}

// BumpConfigVersion sets config_version = core.CurrentConfigVersion in the active config file.
func BumpConfigVersion(root string, dryRun bool) (bool, error) {
	cfgPath := ActiveConfigPath(root)
	return patchJSONObject(cfgPath, dryRun, func(obj map[string]json.RawMessage) (bool, error) {
		var cur int
		if raw, ok := obj["config_version"]; ok && json.Unmarshal(raw, &cur) == nil && cur >= core.CurrentConfigVersion {
			return false, nil
		}
		if err := setJSONField(obj, "config_version", core.CurrentConfigVersion); err != nil {
			return false, err
		}
		return true, nil
	})
}

// DetectRecommendedGitPreset returns the statically recommended GitFlow preset
// ("trunk", "release", "gitflow", or "env") for root.
func DetectRecommendedGitPreset(root string) string {
	wsMode := workspace.IsWorkspace(root)
	var servicePaths []string
	if wsMode {
		for _, svc := range loadWorkspaceServicesNoGit(root, nil) {
			if svc.absPath != "" {
				servicePaths = append(servicePaths, svc.absPath)
			}
		}
	}
	det, _ := detectGitPolicy(root, wsMode, servicePaths, nil)
	if det != nil && det.RecommendedPreset != "" {
		return det.RecommendedPreset
	}
	return "trunk"
}

// SyncUpgradeInput holds the selections collected by the interactive wizard or delta upgrade.
type SyncUpgradeInput struct {
	ConfigVersion       int
	Runtime             string
	RoleModels          map[string][]core.RoleModelConfig
	RuntimeModels       map[string]core.RuntimeModelConfig
	RootGitPreset       map[string]any
	ServiceGitOverrides map[string]map[string]any // key: relative service path
	Council             *core.CouncilConfig
	EmbeddedDocs          *bool
	RoutineChecks         []string
	SetRoutineChecks      bool
	TimeoutSeconds        int
	CreateWorktreeInclude []string
	EnableClaudeBridge    bool
	EnableClaudeHook      bool
}

// SyncUpgradeResult describes files modified by ApplySyncUpgrade.
type SyncUpgradeResult struct {
	RootTouched    []string
	ServiceTouched []string
	AgentsResult   agentsSyncResult
}

// ApplyTicketFields populates ticket enforcement fields on a GitFlow preset map.
func ApplyTicketFields(fields map[string]any) {
	if fields == nil {
		return
	}
	fields["ticket_pattern"] = "[A-Z]+-[0-9]+"
	fields["require_ticket_in_branch"] = true
	fields["require_ticket_in_commit"] = true
	fields["artifacts_commit_message"] = "docs: [{ticket}] record {slug} artifacts"
	fields["merge_message_template"] = "chore: [{ticket}] merge {branch}"
}

func mergeGitPresetIntoRaw(obj map[string]json.RawMessage, preset map[string]any, errCtx string) error {
	gitObj := map[string]any{}
	if rawGit, ok := obj["git"]; ok && len(rawGit) > 0 {
		if err := json.Unmarshal(rawGit, &gitObj); err != nil || gitObj == nil {
			return fmt.Errorf("Неверный формат git в %s", errCtx)
		}
	}
	tmp := map[string]any{"git": gitObj}
	MergePreset(tmp, preset)
	return setJSONField(obj, "git", tmp["git"])
}

// ApplySyncUpgrade applies interactive wizard / delta-upgrade selections to the active config
// (and optional service .yah.json overrides without committing inside external service repos).
func ApplySyncUpgrade(root string, in SyncUpgradeInput) (SyncUpgradeResult, error) {
	var res SyncUpgradeResult
	rootCfgRel := ActiveConfigRelPath(root)
	rootCfgPath := filepath.Join(root, filepath.FromSlash(rootCfgRel))
	needRootPatch := in.ConfigVersion > 0 || in.Runtime != "" || len(in.RoleModels) > 0 || len(in.RuntimeModels) > 0 ||
		in.RootGitPreset != nil || in.Council != nil || in.EmbeddedDocs != nil || in.SetRoutineChecks || len(in.RoutineChecks) > 0
	if needRootPatch {
		changed, err := patchJSONObject(rootCfgPath, false, func(obj map[string]json.RawMessage) (bool, error) {
			dirty := false
			if in.Runtime != "" {
				if err := setJSONField(obj, "runtime", in.Runtime); err != nil {
					return false, err
				}
				dirty = true
			}
			if len(in.RoleModels) > 0 {
				if err := setJSONField(obj, "role_models", in.RoleModels); err != nil {
					return false, err
				}
				dirty = true
			}
			if len(in.RuntimeModels) > 0 {
				if err := setJSONField(obj, "runtime_models", in.RuntimeModels); err != nil {
					return false, err
				}
				dirty = true
			}
			if in.RootGitPreset != nil {
				if err := mergeGitPresetIntoRaw(obj, in.RootGitPreset, rootCfgRel); err != nil {
					return false, err
				}
				dirty = true
			}
			if in.Council != nil {
				if err := setJSONField(obj, "council", in.Council); err != nil {
					return false, err
				}
				dirty = true
			}
			if in.EmbeddedDocs != nil {
				if err := setJSONField(obj, "embedded_docs", *in.EmbeddedDocs); err != nil {
					return false, err
				}
				dirty = true
			}
			if in.SetRoutineChecks || len(in.RoutineChecks) > 0 {
				checks := in.RoutineChecks
				if checks == nil {
					checks = []string{}
				}
				if err := setJSONField(obj, "routine_checks", checks); err != nil {
					return false, err
				}
				if _, hasTimeout := obj["timeout_seconds"]; !hasTimeout && in.TimeoutSeconds > 0 && len(checks) > 0 {
					if err := setJSONField(obj, "timeout_seconds", in.TimeoutSeconds); err != nil {
						return false, err
					}
				}
				dirty = true
			}
			if in.ConfigVersion > 0 {
				if err := setJSONField(obj, "config_version", in.ConfigVersion); err != nil {
					return false, err
				}
				dirty = true
			}
			return dirty, nil
		})
		if err != nil {
			return res, err
		}
		if changed {
			res.RootTouched = append(res.RootTouched, rootCfgRel)
		}
	}

	if in.EmbeddedDocs != nil && *in.EmbeddedDocs {
		agRes, err := SyncAgentsManagedBlock(root, false)
		if err != nil {
			return res, err
		}
		res.AgentsResult = agRes
		if agRes.Touched {
			res.RootTouched = append(res.RootTouched, "AGENTS.md")
		}
	}

	if len(in.CreateWorktreeInclude) > 0 {
		created, err := EnsureWorktreeInclude(root, in.CreateWorktreeInclude)
		if err != nil {
			return res, err
		}
		if created {
			res.RootTouched = append(res.RootTouched, ".worktreeinclude")
		}
	}

	if in.EnableClaudeBridge {
		touched, _, err := EnsureClaudeBridge(root)
		if err != nil {
			return res, err
		}
		if touched {
			res.RootTouched = append(res.RootTouched, "CLAUDE.md")
		}
	}

	if in.EnableClaudeHook {
		changed, err := EnsureClaudeSessionStartHook(root, false)
		if err != nil {
			return res, err
		}
		if changed {
			res.RootTouched = append(res.RootTouched, ".claude/settings.json")
		}
	}

	if len(in.ServiceGitOverrides) > 0 {
		svcPaths := make([]string, 0, len(in.ServiceGitOverrides))
		for p := range in.ServiceGitOverrides {
			svcPaths = append(svcPaths, p)
		}
		sort.Strings(svcPaths)
		for _, relPath := range svcPaths {
			preset := in.ServiceGitOverrides[relPath]
			if len(preset) == 0 {
				continue
			}
			svcCfgPath := filepath.Join(root, filepath.FromSlash(relPath), ".yah.json")
			changed, err := patchJSONObject(svcCfgPath, false, func(obj map[string]json.RawMessage) (bool, error) {
				if err := mergeGitPresetIntoRaw(obj, preset, relPath+"/.yah.json"); err != nil {
					return false, err
				}
				return true, nil
			})
			if err != nil {
				return res, err
			}
			if changed {
				res.ServiceTouched = append(res.ServiceTouched, filepath.ToSlash(filepath.Join(relPath, ".yah.json")))
			}
		}
	}

	return res, nil
}

// EmbeddedCleanupCommand returns a ready-to-run shell command (`git rm` or `rm`)
// for unmodified managed template files listed in docs/agent-workflow/installed-files.txt.
func EmbeddedCleanupCommand(root string, isGit bool) string {
	if abs, err := filepath.Abs(root); err == nil {
		if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
			root = resolved
		} else {
			root = abs
		}
	}
	manifestPath := filepath.Join(root, "docs", "agent-workflow", "installed-files.txt")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return ""
	}
	var removable []string
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), " ", 2)
		if len(parts) != 2 {
			continue
		}
		dig := strings.TrimSpace(parts[0])
		rawRel := strings.TrimSpace(parts[1])
		if rawRel == "" || filepath.IsAbs(rawRel) || strings.HasPrefix(rawRel, "/") || strings.HasPrefix(rawRel, "\\") {
			continue
		}
		rel := filepath.ToSlash(filepath.Clean(rawRel))
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || rel == "AGENTS.md" {
			continue
		}
		if err := checkParentDirsInsideTarget(root, rel); err != nil {
			continue
		}
		dst := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Lstat(dst)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		curData, err := os.ReadFile(dst)
		if err != nil || core.BytesDigest(curData) != dig {
			continue
		}
		removable = append(removable, rel)
	}
	if len(removable) == 0 {
		return ""
	}
	sort.Strings(removable)
	quoted := make([]string, len(removable))
	for i, p := range removable {
		quoted[i] = core.ShellQuote(p)
	}
	if isGit {
		return "git rm -- " + strings.Join(quoted, " ")
	}
	return "rm -f -- " + strings.Join(quoted, " ")
}

// CommitSyncFiles commits root changes made by sync or delta upgrade.
func CommitSyncFiles(ctx context.Context, git core.GitRunner, root string, noCommit bool, msg string, out, errOut io.Writer, paths []string) {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	commitManagedFiles(ctx, git, root, noCommit, msg, out, errOut, paths)
}

// PrintSyncSummary prints all warnings, hints, skipped interactive steps, cleanup commands,
// and legacy CLI audit results strictly after all auto-commits.
func PrintSyncSummary(ctx context.Context, git core.GitRunner, rep SyncReport, out io.Writer) {
	if out == nil {
		out = os.Stdout
	}
	for _, w := range rep.Warnings {
		fmt.Fprintln(out, w)
	}
	for _, h := range rep.Hints {
		fmt.Fprintln(out, "Подсказка:", h)
	}
	if len(rep.SkippedSteps) > 0 {
		titles := make([]string, len(rep.SkippedSteps))
		for i, s := range rep.SkippedSteps {
			titles[i] = s.Title
		}
		fmt.Fprintf(out, "\nПропущенные шаги обновления (запусти `yah sync` повторно для завершения): %s\n", strings.Join(titles, ", "))
	} else if len(rep.PendingSteps) > 0 {
		titles := make([]string, len(rep.PendingSteps))
		for i, s := range rep.PendingSteps {
			titles[i] = s.Title
		}
		fmt.Fprintf(out, "\nОстались ненастроенные шаги обновления (запусти `yah sync` в интерактивном терминале): %s\n", strings.Join(titles, ", "))
	}
	if rep.EmbeddedCleanupCmd != "" {
		fmt.Fprintf(out, "\nВключён embedded_docs: true. Чтобы удалить немодифицированные копии инструкций, выполни:\n  %s\n", rep.EmbeddedCleanupCmd)
	}
	for _, r := range rep.ServiceGitReminders {
		fmt.Fprintln(out, r)
	}
	if len(rep.LegacyCLI) > 0 {
		fmt.Fprintln(out, "\nНайдены устаревшие вызовы CLI (v0.1–v0.2):")
		for _, hit := range rep.LegacyCLI {
			fmt.Fprintf(out, "  • %s:%d — %s\n", hit.Path, hit.Line, hit.Marker)
		}
	}
	if !rep.DryRun {
		var extraHints []string
		if !isSelfHost(rep.Target) && !targetConfigHasKey(rep.Target, "auto") {
			extraHints = append(extraHints, `Delivery Autopilot ("auto" в .yah.json): работает из коробки (stop_at: "accepted"); при желании настрой draft-pr/finish или escalate_paths (см. yah info config).`)
		}
		PrintOptionalHints(ctx, git, rep.Target, rep.WorkspaceMode, rep.WorkspaceExisted, out, extraHints...)
	}
}
