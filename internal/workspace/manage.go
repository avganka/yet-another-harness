package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/guardrails"
)

// ListServiceSkills returns synced workspace skill directory names owned by serviceName.
func ListServiceSkills(workspaceRoot, serviceName string) []string {
	dstRoot := filepath.Join(workspaceRoot, ".agents", "skills")
	entries, err := os.ReadDir(dstRoot)
	if err != nil {
		return nil
	}
	var owned []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		marker := filepath.Join(dstRoot, entry.Name(), SkillOwnerMarker)
		if data, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(data)) == serviceName {
			owned = append(owned, entry.Name())
		}
	}
	sort.Strings(owned)
	return owned
}

// ListCustomSkills returns non-core skill names inside <repoRoot>/.agents/skills/.
func ListCustomSkills(repoRoot string) []string {
	skillsRoot := filepath.Join(repoRoot, ".agents", "skills")
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return nil
	}
	var found []string
	for _, entry := range entries {
		if !entry.IsDir() || CoreSkillNames[entry.Name()] {
			continue
		}
		if isFile(filepath.Join(skillsRoot, entry.Name(), "SKILL.md")) {
			found = append(found, entry.Name())
		}
	}
	sort.Strings(found)
	return found
}

// InitWorkspaceFile creates an empty workspace.json container without auto-discovering services.
func InitWorkspaceFile(workspaceRoot string, overwrite bool) (string, map[string]any, bool, error) {
	resolved := resolveClean(workspaceRoot)
	target := ConfigPath(resolved)
	if isFile(target) && !overwrite {
		data, err := os.ReadFile(target)
		if err != nil {
			return "", nil, false, err
		}
		var existing map[string]any
		if err := json.Unmarshal(data, &existing); err != nil {
			return "", nil, false, err
		}
		return target, existing, false, nil
	}
	payload := map[string]any{
		"repos_dir": DefaultReposDir,
		"repos":     map[string]any{},
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", nil, false, err
	}
	if err := os.WriteFile(target, append(encoded, '\n'), 0o644); err != nil {
		return "", nil, false, err
	}
	return target, payload, true, nil
}

func workspaceDefaultBranch(resolvedWS string, raw map[string]any) string {
	if gateCfg, err := core.LoadGateConfig(resolvedWS); err == nil && gateCfg.Git != nil {
		if b := strings.TrimSpace(gateCfg.Git.DefaultBranch); b != "" {
			return b
		}
	}
	if raw != nil {
		if v, ok := raw["default_branch"].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return "main"
}

func resolveServiceBranchForRegister(ctx context.Context, git core.GitRunner, resolvedRepo, requestedBranch, wsBranch string) (branch string, writeToWorkspaceJSON bool) {
	localBranch := ""
	if localGate, err := core.LoadGateConfig(resolvedRepo); err == nil && localGate.Git != nil {
		localBranch = strings.TrimSpace(localGate.Git.DefaultBranch)
	}
	explicit := strings.TrimSpace(requestedBranch)
	switch {
	case explicit != "":
		branch = explicit
	case localBranch != "":
		branch = localBranch
	default:
		branch = DetectDefaultBranch(ctx, git, resolvedRepo)
	}
	writeToWorkspaceJSON = explicit != "" || (localBranch == "" && branch != wsBranch)
	return branch, writeToWorkspaceJSON
}

// EnsureGitignore ensures repos/ and workspace.local.json are ignored in .gitignore.
func EnsureGitignore(workspaceRoot string) ([]string, error) {
	gitignore := filepath.Join(workspaceRoot, ".gitignore")
	var existing []string
	existingSet := map[string]bool{}
	if data, err := os.ReadFile(gitignore); err == nil {
		for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			existing = append(existing, line)
			existingSet[line] = true
		}
		if len(existing) > 0 && existing[len(existing)-1] == "" {
			existing = existing[:len(existing)-1]
		}
	}
	want := []string{DefaultReposDir + "/", LocalConfigName}
	var added []string
	for _, entry := range want {
		if !existingSet[entry] {
			added = append(added, entry)
		}
	}
	if len(added) > 0 {
		all := append(existing, added...)
		body := strings.TrimLeft(strings.Join(all, "\n"), "\n") + "\n"
		if err := os.WriteFile(gitignore, []byte(body), 0o644); err != nil {
			return nil, err
		}
	}
	return added, nil
}

func syncServiceSkills(workspaceRoot, name, repoPath string) ([]string, error) {
	srcSkills := filepath.Join(repoPath, ".agents", "skills")
	dstRoot := filepath.Join(workspaceRoot, ".agents", "skills")
	wanted := map[string]string{}
	if entries, err := os.ReadDir(srcSkills); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			childPath := filepath.Join(srcSkills, entry.Name())
			if isFile(filepath.Join(childPath, "SKILL.md")) && repoNameRe.MatchString(strings.ToLower(entry.Name())) {
				wanted[name+"--"+entry.Name()] = childPath
			}
		}
	}

	// Remove stale skills previously owned by this service.
	if entries, err := os.ReadDir(dstRoot); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dirPath := filepath.Join(dstRoot, entry.Name())
			marker := filepath.Join(dirPath, SkillOwnerMarker)
			if data, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(data)) == name {
				if _, stillWanted := wanted[entry.Name()]; !stillWanted {
					_ = os.RemoveAll(dirPath)
				}
			}
		}
	}

	targetNames := make([]string, 0, len(wanted))
	for t := range wanted {
		targetNames = append(targetNames, t)
	}
	sort.Strings(targetNames)

	var synced []string
	for _, targetName := range targetNames {
		if err := os.MkdirAll(dstRoot, 0o755); err != nil {
			return nil, err
		}
		dstDir := filepath.Join(dstRoot, targetName)
		if _, err := os.Stat(dstDir); err == nil {
			marker := filepath.Join(dstDir, SkillOwnerMarker)
			data, merr := os.ReadFile(marker)
			if merr != nil || strings.TrimSpace(string(data)) != name {
				return nil, fmt.Errorf("Папка скилла %s уже существует и не принадлежит сервису «%s».", dstDir, name)
			}
			if err := os.RemoveAll(dstDir); err != nil {
				return nil, err
			}
		}
		if err := copyDir(wanted[targetName], dstDir); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dstDir, SkillOwnerMarker), []byte(name+"\n"), 0o644); err != nil {
			return nil, err
		}
		synced = append(synced, targetName)
	}
	return synced, nil
}

func removeServiceSkills(workspaceRoot, name string) []string {
	dstRoot := filepath.Join(workspaceRoot, ".agents", "skills")
	entries, err := os.ReadDir(dstRoot)
	if err != nil {
		return nil
	}
	var removed []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dirPath := filepath.Join(dstRoot, entry.Name())
		marker := filepath.Join(dirPath, SkillOwnerMarker)
		if data, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(data)) == name {
			_ = os.RemoveAll(dirPath)
			removed = append(removed, entry.Name())
		}
	}
	sort.Strings(removed)
	return removed
}

type serviceContext struct {
	RepoKindInfo
	ProfileFiles  []string
	RoutineChecks []string
	ArchDigest    []string
}

func inspectServiceContext(repoPath string, info RepoEntry) serviceContext {
	var profileFiles []string
	for _, rel := range ServiceProfileFiles {
		if isFile(filepath.Join(repoPath, rel)) {
			profileFiles = append(profileFiles, rel)
		}
	}
	detected, _ := DetectRepoKind(repoPath, info.Kind)

	rawChecks := info.RoutineChecks
	if gatesCfg, err := core.LoadGateConfig(repoPath); err == nil {
		if gatesCfg.HasPacks && !core.IsAutoPacks(gatesCfg.Packs) {
			detected.Packs = gatesCfg.Packs
			detected.IsFrontend = core.HasPack(gatesCfg.Packs, "frontend")
		}
		if gatesCfg.HasRoutineChecks {
			rawChecks = gatesCfg.RoutineChecks
		}
	}
	var checks []string
	for _, c := range rawChecks {
		if strings.TrimSpace(c) != "" {
			checks = append(checks, c)
		}
	}

	var digestLines []string
	if data, err := os.ReadFile(filepath.Join(repoPath, "ARCHITECTURE.md")); err == nil {
		for _, rawLine := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			stripped := strings.TrimSpace(rawLine)
			if stripped == "" || strings.HasPrefix(stripped, ">") || strings.HasPrefix(stripped, "<!--") || strings.HasPrefix(stripped, "# ") {
				continue
			}
			digestLines = append(digestLines, stripped)
			if len(digestLines) >= 8 {
				break
			}
		}
	}

	return serviceContext{
		RepoKindInfo:  detected,
		ProfileFiles:  profileFiles,
		RoutineChecks: checks,
		ArchDigest:    digestLines,
	}
}

// RenderServicesDoc regenerates docs/workspace-services.md from workspace.json.
func RenderServicesDoc(ctx context.Context, git core.GitRunner, workspaceRoot string) (string, error) {
	resolved := resolveClean(workspaceRoot)
	cfg, err := LoadConfig(ctx, git, resolved)
	if err != nil {
		return "", err
	}
	if len(cfg.Repos) == 0 {
		docPath := filepath.Join(resolved, ServicesDoc)
		if isFile(docPath) {
			_ = os.Remove(docPath)
		}
		return "", nil
	}
	idx, err := BuildIndex(ctx, git, resolved, cfg)
	if err != nil {
		return "", err
	}
	return renderServicesDocFromIndex(resolved, cfg, idx)
}

func renderServicesDocFromIndex(resolved string, cfg Config, idx Index) (string, error) {
	docPath := filepath.Join(resolved, ServicesDoc)
	if len(cfg.Repos) == 0 {
		if isFile(docPath) {
			_ = os.Remove(docPath)
		}
		return "", nil
	}

	var lines []string
	if cfg.EffectivePromptMode() == "compact" {
		lines = renderCompactServicesDoc(idx)
	} else {
		lines = renderDetailedServicesDoc(idx)
	}

	if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(docPath, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return "", err
	}
	return ServicesDoc, nil
}

func renderCompactServicesDoc(idx Index) []string {
	feCount, beCount := FrontendBackendCounts(idx)
	lines := []string{
		"# Зарегистрированные сервисы workspace",
		"",
		"<!-- Автогенерируемый компактный каталог: обновляется через yah workspace sync -->",
		fmt.Sprintf("Всего сервисов: **%d** (frontend: %d, backend/service: %d). Для поиска и деталей используй `yah workspace find`, `yah workspace grep`, `yah workspace info <repo...>`.",
			len(idx.Repos), feCount, beCount),
		"",
	}
	byDomain := map[string][]RepoIndexEntry{}
	for _, r := range idx.Repos {
		dom := strings.TrimSpace(r.Domain)
		if dom == "" {
			dom = "general"
		}
		byDomain[dom] = append(byDomain[dom], r)
	}
	domains := make([]string, 0, len(byDomain))
	for d := range byDomain {
		domains = append(domains, d)
	}
	sort.Strings(domains)
	for _, dom := range domains {
		group := byDomain[dom]
		sort.Slice(group, func(i, j int) bool { return group[i].Name < group[j].Name })
		lines = append(lines, fmt.Sprintf("## %s (%d)", dom, len(group)), "")
		lines = append(lines, "| Сервис | Тип | Стек | Ветка | Описание |")
		lines = append(lines, "|---|---|---|---|---|")
		for _, r := range group {
			stack := append([]string(nil), r.Languages...)
			if len(r.UIStack) > 0 {
				stack = append(stack, r.UIStack...)
			}
			stackStr := strings.Join(stack, ", ")
			if stackStr == "" {
				stackStr = "—"
			}
			summary := strings.ReplaceAll(r.Summary, "|", "/")
			if summary == "" {
				summary = "—"
			}
			lines = append(lines, fmt.Sprintf("| `%s` | `%s` | %s | `%s` | %s |",
				r.Name, r.Kind, stackStr, r.DefaultBranch, summary))
		}
		lines = append(lines, "")
	}
	return lines
}

func renderDetailedServicesDoc(idx Index) []string {
	lines := []string{
		"# Зарегистрированные сервисы workspace",
		"",
		"<!-- Автогенерируемый файл: обновляется через yah workspace register / sync / unregister -->",
		"",
	}
	names := make([]string, 0, len(idx.Repos))
	for name := range idx.Repos {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		r := idx.Repos[name]
		lines = append(lines, "## "+name, "")
		lines = append(lines, fmt.Sprintf("- Путь — `%s`", r.Path))
		lines = append(lines, fmt.Sprintf("- Основная ветка — `%s`", r.DefaultBranch))
		if r.Domain != "" {
			lines = append(lines, fmt.Sprintf("- Домен — `%s`", r.Domain))
		}
		if r.Exists {
			if r.IsFrontend {
				details := strings.Join(r.UIStack, ", ")
				if details == "" {
					if r.HasDesignDoc {
						details = "DESIGN.md"
					} else {
						details = "задан в workspace.json"
					}
				}
				lines = append(lines, fmt.Sprintf("- Тип сервиса — `frontend` (%s)", details))
				if !r.HasDesignDoc {
					lines = append(lines, "- Дизайн-система — `DESIGN.md` отсутствует (рекомендуется `$project-init` или фиксация в первой фиче)")
				}
				lines = append(lines, "- Фронтовые скиллы — `$ui-design`, `$de-slop`")
				if len(r.BrowserTools) > 0 {
					tools := make([]string, len(r.BrowserTools))
					for i, t := range r.BrowserTools {
						tools[i] = "`" + t + "`"
					}
					lines = append(lines, "- Браузерные проверки — "+strings.Join(tools, ", "))
				}
			} else if r.Kind == "backend" {
				lines = append(lines, "- Тип сервиса — `backend`")
			}
			if r.Kind == "backend" || core.HasPack(r.Packs, "backend") {
				if skill, ok := core.PackSkill("backend"); ok {
					lines = append(lines, fmt.Sprintf("- Бэкенд-скиллы — `$%s`", skill))
				}
			}
			filesText := "нет"
			if len(r.ProfileFiles) > 0 {
				wrapped := make([]string, len(r.ProfileFiles))
				for i, f := range r.ProfileFiles {
					wrapped[i] = "`" + f + "`"
				}
				filesText = strings.Join(wrapped, ", ")
			}
			lines = append(lines, "- Локальные файлы сервиса — "+filesText)
			if len(r.RoutineChecks) > 0 {
				wrapped := make([]string, len(r.RoutineChecks))
				for i, c := range r.RoutineChecks {
					wrapped[i] = "`" + c + "`"
				}
				lines = append(lines, "- Быстрые проверки — "+strings.Join(wrapped, "; "))
			}
			if len(r.SyncedSkills) > 0 {
				wrapped := make([]string, len(r.SyncedSkills))
				for i, s := range r.SyncedSkills {
					wrapped[i] = "`$" + s + "`"
				}
				lines = append(lines, "- Подтянутые скиллы — "+strings.Join(wrapped, ", "))
			}
			if len(r.ArchDigest) > 0 {
				lines = append(lines, "- Кратко из `ARCHITECTURE.md`:")
				for _, item := range r.ArchDigest {
					clean := strings.TrimLeft(strings.TrimLeft(item, "- "), "# ")
					lines = append(lines, "  - "+clean)
				}
			}
		} else {
			lines = append(lines, fmt.Sprintf("- Статус — репозиторий недоступен по пути `%s`", r.MainPath))
		}
		lines = append(lines, "")
	}
	return lines
}

// AddRepoOptions configures workspace repository registration.
type AddRepoOptions struct {
	Name          string
	DefaultBranch string
	Kind          string
	Domain        string
	Summary       string
	Tags          []string
	DependsOn     []string
	WithHooks     bool
}

// AddRepo registers a repository in workspace.json, syncs its skills/profile, and optionally installs hooks.
func AddRepo(ctx context.Context, git core.GitRunner, workspaceRoot, repoPath string, opts AddRepoOptions) (map[string]any, error) {
	resolvedWS := resolveClean(workspaceRoot)
	target := ConfigPath(resolvedWS)
	if !isFile(target) {
		if _, _, _, err := InitWorkspaceFile(resolvedWS, false); err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if _, ok := raw["repos_dir"]; !ok {
		raw["repos_dir"] = DefaultReposDir
	}
	reposMap, _ := raw["repos"].(map[string]any)
	if reposMap == nil {
		reposMap = map[string]any{}
		raw["repos"] = reposMap
	}

	resolvedRepo := resolveClean(expandUser(repoPath))
	if !IsGitRepo(ctx, git, resolvedRepo) {
		return nil, fmt.Errorf("Папка не является Git-репозиторием: %s", resolvedRepo)
	}
	candidateName := opts.Name
	if candidateName == "" {
		candidateName = filepath.Base(resolvedRepo)
	}
	repoName, err := validateRepoName(strings.ToLower(candidateName), false)
	if err != nil {
		return nil, err
	}
	wsBranch := workspaceDefaultBranch(resolvedWS, raw)
	branch, writeBranch := resolveServiceBranchForRegister(ctx, git, resolvedRepo, opts.DefaultBranch, wsBranch)
	validatedKind, err := ValidateRepoKind(opts.Kind)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(resolvedWS, resolvedRepo)
	if err != nil {
		rel = resolvedRepo
	}
	rel = filepath.ToSlash(rel)

	entry := map[string]any{}
	if prev, ok := reposMap[repoName].(map[string]any); ok {
		for k, v := range prev {
			entry[k] = v
		}
	}
	entry["path"] = rel
	if writeBranch {
		entry["default_branch"] = branch
	} else {
		delete(entry, "default_branch")
	}
	if validatedKind == "auto" {
		delete(entry, "kind")
	} else if validatedKind != "" {
		entry["kind"] = validatedKind
	}
	if strings.TrimSpace(opts.Domain) != "" {
		entry["domain"] = strings.TrimSpace(opts.Domain)
	}
	if strings.TrimSpace(opts.Summary) != "" {
		entry["summary"] = strings.TrimSpace(opts.Summary)
	}
	if len(opts.Tags) > 0 {
		entry["tags"] = opts.Tags
	}
	if len(opts.DependsOn) > 0 {
		entry["depends_on"] = opts.DependsOn
	}

	var hooksResult map[string]string
	if opts.WithHooks {
		ws, err := core.LoadGateConfig(resolvedWS)
		if err != nil {
			return nil, err
		}
		local, err := core.LoadGateConfig(resolvedRepo)
		if err != nil {
			return nil, err
		}
		g := core.MergeGitConfig(ws.Git, local.Git)
		g.DefaultBranch = branch
		hooksResult, err = guardrails.InstallConfig(ctx, git, resolvedRepo, g)
		if err != nil {
			return nil, err
		}
		for _, v := range hooksResult {
			if v == "installed" {
				entry["hooks_managed"] = true
				break
			}
		}
	}

	reposMap[repoName] = entry
	encoded, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(target, append(encoded, '\n'), 0o644); err != nil {
		return nil, err
	}

	var syncedSkills []string
	if cfgNow, cerr := LoadConfig(ctx, git, resolvedWS); cerr == nil && cfgNow.EffectiveSyncServiceSkills() {
		syncedSkills, err = syncServiceSkills(resolvedWS, repoName, resolvedRepo)
		if err != nil {
			return nil, err
		}
	}
	sctx := inspectServiceContext(resolvedRepo, RepoEntry{
		Name:          repoName,
		Path:          rel,
		MainPath:      resolvedRepo,
		DefaultBranch: branch,
		Kind:          validatedKind,
	})
	doc, err := RenderServicesDoc(ctx, git, resolvedWS)
	if err != nil {
		return nil, err
	}
	var recommended []string
	seenRec := map[string]bool{}
	addRec := func(skill string) {
		if skill == "" || seenRec[skill] {
			return
		}
		seenRec[skill] = true
		recommended = append(recommended, skill)
	}
	if sctx.IsFrontend {
		if skill, ok := core.PackSkill("frontend"); ok {
			addRec(skill)
		}
		addRec("de-slop")
	}
	if sctx.Kind == "backend" || core.HasPack(sctx.Packs, "backend") {
		if skill, ok := core.PackSkill("backend"); ok {
			addRec(skill)
		}
	}
	for _, sk := range syncedSkills {
		addRec(sk)
	}
	out := map[string]any{
		"name":               repoName,
		"path":               rel,
		"default_branch":     branch,
		"resolved":           resolvedRepo,
		"kind":               sctx.Kind,
		"is_frontend":        sctx.IsFrontend,
		"ui_stack":           sctx.UIStack,
		"has_design_doc":     sctx.HasDesignDoc,
		"profile_files":      sctx.ProfileFiles,
		"routine_checks":     sctx.RoutineChecks,
		"synced_skills":      syncedSkills,
		"recommended_skills": recommended,
		"services_doc":       doc,
	}
	if hooksResult != nil {
		out["hooks"] = hooksResult
	}
	return out, nil
}

// AddReposBulk registers multiple repositories in one batch, performing a single
// index rebuild and docs/workspace-services.md render at the end.
func AddReposBulk(ctx context.Context, git core.GitRunner, workspaceRoot string, repoPaths []string, opts AddRepoOptions) (map[string]any, error) {
	resolvedWS := resolveClean(workspaceRoot)
	target := ConfigPath(resolvedWS)
	if !isFile(target) {
		if _, _, _, err := InitWorkspaceFile(resolvedWS, false); err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if _, ok := raw["repos_dir"]; !ok {
		raw["repos_dir"] = DefaultReposDir
	}
	reposMap, _ := raw["repos"].(map[string]any)
	if reposMap == nil {
		reposMap = map[string]any{}
		raw["repos"] = reposMap
	}
	validatedKind, err := ValidateRepoKind(opts.Kind)
	if err != nil {
		return nil, err
	}
	var wsGateCfg core.GateConfig
	if opts.WithHooks {
		wsGateCfg, err = core.LoadGateConfig(resolvedWS)
		if err != nil {
			return nil, err
		}
	}

	type bulkItem struct {
		name        string
		resolved    string
		rel         string
		branch      string
		writeBranch bool
		hooksRes    map[string]string
		hooksUsed   bool
		skipped     bool
		err         error
	}
	wsBranch := workspaceDefaultBranch(resolvedWS, raw)
	items := make([]bulkItem, len(repoPaths))
	runPool(len(repoPaths), DefaultWorkerConcurrency, func(i int) {
		resolvedRepo := resolveClean(expandUser(repoPaths[i]))
		if resolvedRepo == resolvedWS || !IsGitRepo(ctx, git, resolvedRepo) {
			items[i] = bulkItem{resolved: resolvedRepo, skipped: true}
			return
		}
		repoName, verr := validateRepoName(strings.ToLower(filepath.Base(resolvedRepo)), false)
		if verr != nil {
			items[i] = bulkItem{resolved: resolvedRepo, err: verr}
			return
		}
		branch, writeBranch := resolveServiceBranchForRegister(ctx, git, resolvedRepo, opts.DefaultBranch, wsBranch)
		rel, rerr := filepath.Rel(resolvedWS, resolvedRepo)
		if rerr != nil {
			rel = resolvedRepo
		}
		rel = filepath.ToSlash(rel)
		item := bulkItem{name: repoName, resolved: resolvedRepo, rel: rel, branch: branch, writeBranch: writeBranch}
		if opts.WithHooks {
			localCfg, lerr := core.LoadGateConfig(resolvedRepo)
			if lerr != nil {
				items[i] = bulkItem{resolved: resolvedRepo, err: lerr}
				return
			}
			g := core.MergeGitConfig(wsGateCfg.Git, localCfg.Git)
			g.DefaultBranch = branch
			hres, herr := guardrails.InstallConfig(ctx, git, resolvedRepo, g)
			if herr != nil {
				items[i] = bulkItem{resolved: resolvedRepo, err: herr}
				return
			}
			item.hooksRes = hres
			for _, v := range hres {
				if v == "installed" {
					item.hooksUsed = true
					break
				}
			}
		}
		items[i] = item
	})

	var registered []string
	var skipped []string
	seenNames := map[string]string{}
	for _, item := range items {
		if item.err != nil {
			return nil, item.err
		}
		if item.skipped {
			skipped = append(skipped, item.resolved)
			continue
		}
		if prevPath, dup := seenNames[item.name]; dup {
			if prevPath == item.resolved {
				continue
			}
			return nil, fmt.Errorf("Коллизия имени репозитория «%s» при пакетной регистрации: %s и %s.", item.name, prevPath, item.resolved)
		}
		seenNames[item.name] = item.resolved
		entry := map[string]any{}
		if prev, ok := reposMap[item.name].(map[string]any); ok {
			for k, v := range prev {
				entry[k] = v
			}
		}
		entry["path"] = item.rel
		if item.writeBranch {
			entry["default_branch"] = item.branch
		} else {
			delete(entry, "default_branch")
		}
		if validatedKind == "auto" {
			delete(entry, "kind")
		} else if validatedKind != "" {
			entry["kind"] = validatedKind
		}
		if strings.TrimSpace(opts.Domain) != "" {
			entry["domain"] = strings.TrimSpace(opts.Domain)
		}
		if strings.TrimSpace(opts.Summary) != "" {
			entry["summary"] = strings.TrimSpace(opts.Summary)
		}
		if len(opts.Tags) > 0 {
			entry["tags"] = opts.Tags
		}
		if len(opts.DependsOn) > 0 {
			entry["depends_on"] = opts.DependsOn
		}
		if item.hooksUsed {
			entry["hooks_managed"] = true
		}
		reposMap[item.name] = entry
		registered = append(registered, item.name)
	}
	sort.Strings(registered)

	encoded, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(target, append(encoded, '\n'), 0o644); err != nil {
		return nil, err
	}

	syncRes, err := SyncWorkspace(ctx, git, resolvedWS)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"registered":   registered,
		"count":        len(registered),
		"skipped":      skipped,
		"services_doc": syncRes["services_doc"],
	}, nil
}

// DiscoverGitReposInDir returns sorted immediate subdirectories of dir that are Git repositories.
func DiscoverGitReposInDir(ctx context.Context, git core.GitRunner, dir string) ([]string, error) {
	resolved := resolveClean(expandUser(dir))
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			dirs = append(dirs, filepath.Join(resolved, e.Name()))
		}
	}
	isRepo := make([]bool, len(dirs))
	runPool(len(dirs), DefaultWorkerConcurrency, func(i int) {
		isRepo[i] = IsGitRepo(ctx, git, dirs[i])
	})
	var found []string
	for i, d := range dirs {
		if isRepo[i] {
			found = append(found, d)
		}
	}
	sort.Strings(found)
	return found, nil
}

// SyncWorkspace re-syncs service skills (per policy), cached metadata index, and docs/workspace-services.md.
func SyncWorkspace(ctx context.Context, git core.GitRunner, workspaceRoot string) (map[string]any, error) {
	resolved := resolveClean(workspaceRoot)
	cfg, err := LoadConfig(ctx, git, resolved)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(cfg.Repos))
	for name := range cfg.Repos {
		names = append(names, name)
	}
	sort.Strings(names)

	doSyncSkills := cfg.EffectiveSyncServiceSkills()
	if doSyncSkills {
		for _, name := range names {
			info := cfg.Repos[name]
			if !IsGitRepo(ctx, git, info.MainPath) {
				continue
			}
			if _, err := syncServiceSkills(resolved, name, info.MainPath); err != nil {
				return nil, err
			}
		}
	} else {
		// Clean up previously synced managed service skills when policy disables root skill sync.
		for _, name := range names {
			removeServiceSkills(resolved, name)
		}
	}

	idx, err := BuildIndex(ctx, git, resolved, cfg)
	if err != nil {
		return nil, err
	}
	doc, err := renderServicesDocFromIndex(resolved, cfg, idx)
	if err != nil {
		return nil, err
	}

	synced := make(map[string]any, len(names))
	for _, name := range names {
		r := idx.Repos[name]
		if !r.Exists {
			synced[name] = map[string]any{"status": "missing", "resolved": r.MainPath}
			continue
		}
		synced[name] = map[string]any{
			"status":            "ok",
			"kind":              r.Kind,
			"is_frontend":       r.IsFrontend,
			"ui_stack":          r.UIStack,
			"has_design_doc":    r.HasDesignDoc,
			"languages":         r.Languages,
			"contracts":         r.Contracts,
			"profile_files":     r.ProfileFiles,
			"routine_checks":    r.RoutineChecks,
			"synced_skills":     r.SyncedSkills,
			"instruction_files": r.InstructionFiles,
		}
	}
	nestedFindings := AuditWorkspaceInstructions(resolved, cfg, idx)
	conflictCount := 0
	for _, f := range nestedFindings {
		if f.Conflict {
			conflictCount++
		}
	}
	return map[string]any{
		"services_doc":          doc,
		"mount_mode":            cfg.EffectiveMountMode(),
		"prompt_mode":           cfg.EffectivePromptMode(),
		"nested_instructions":   nestedFindings,
		"instruction_conflicts": conflictCount,
		"sync_service_skills": doSyncSkills,
		"repos":               synced,
	}, nil
}

// RemoveRepo unregisters a repository and cleans up synced skills, index, hooks, and mounted worktree.
func RemoveRepo(ctx context.Context, git core.GitRunner, workspaceRoot, name string, removeHooks bool) (map[string]any, error) {
	resolvedWS := resolveClean(workspaceRoot)
	target := ConfigPath(resolvedWS)
	if !isFile(target) {
		return nil, fmt.Errorf("Не найден %s.", ConfigName)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	reposMap, _ := raw["repos"].(map[string]any)
	entry, exists := reposMap[name]
	if !exists {
		return nil, fmt.Errorf("Репозиторий «%s» не найден в %s.", name, ConfigName)
	}
	reposDirRaw := DefaultReposDir
	if s, ok := raw["repos_dir"].(string); ok {
		reposDirRaw = s
	}
	reposDir, err := validateReposDir(reposDirRaw)
	if err != nil {
		return nil, err
	}
	delete(reposMap, name)

	var pathStr string
	hooksManaged := false
	switch v := entry.(type) {
	case map[string]any:
		pathStr, _ = v["path"].(string)
		hooksManaged, _ = v["hooks_managed"].(bool)
	case string:
		pathStr = v
	}
	expanded := expandUser(pathStr)
	var resolvedRepo string
	if filepath.IsAbs(expanded) {
		resolvedRepo = resolveClean(expanded)
	} else {
		resolvedRepo = resolveClean(filepath.Join(resolvedWS, expanded))
	}

	unmounted := false
	mountedWT := filepath.Join(resolvedWS, reposDir, name)
	if isDir(mountedWT) && IsGitRepo(ctx, git, mountedWT) && IsGitRepo(ctx, git, resolvedRepo) {
		dirty, _ := git.Run(ctx, mountedWT, "status", "--porcelain", "--untracked-files=all")
		if dirty == "" {
			if err := removeGitWorktree(ctx, git, resolvedRepo, mountedWT, false); err == nil {
				unmounted = true
				container := filepath.Join(resolvedWS, reposDir)
				if entries, err := os.ReadDir(container); err == nil && len(entries) == 0 {
					_ = os.Remove(container)
				}
			}
		}
	}

	removedSkills := removeServiceSkills(resolvedWS, name)

	var hooksRemoved map[string]string
	if (removeHooks || hooksManaged) && IsGitRepo(ctx, git, resolvedRepo) {
		hooksRemoved, err = guardrails.Uninstall(ctx, git, resolvedRepo)
		if err != nil {
			return nil, err
		}
	}

	encoded, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(target, append(encoded, '\n'), 0o644); err != nil {
		return nil, err
	}
	doc, err := RenderServicesDoc(ctx, git, resolvedWS)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"removed":        name,
		"entry":          entry,
		"removed_skills": removedSkills,
		"unmounted":      unmounted,
		"services_doc":   doc,
	}
	if hooksRemoved != nil {
		out["hooks"] = hooksRemoved
	}
	return out, nil
}

// ListRepos returns structured status/profile info for all configured workspace repos.
func ListRepos(ctx context.Context, git core.GitRunner, root string, includeStatus bool) (map[string]any, error) {
	cfg, err := LoadConfig(ctx, git, root)
	if err != nil {
		return nil, err
	}
	idx, err := LoadOrBuildIndex(ctx, git, root, cfg)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(cfg.Repos))
	for name := range cfg.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	rows := make([]map[string]any, len(names))
	runPool(len(names), DefaultWorkerConcurrency, func(i int) {
		name := names[i]
		info := cfg.Repos[name]
		r := idx.Repos[name]
		exists := r.Exists
		if includeStatus {
			exists = IsGitRepo(ctx, git, info.MainPath)
		}
		row := map[string]any{
			"name":             name,
			"path":             info.Path,
			"resolved":         info.MainPath,
			"default_branch":   info.DefaultBranch,
			"domain":           r.Domain,
			"exists":           exists,
			"kind":             r.Kind,
			"is_frontend":      r.IsFrontend,
			"ui_stack":         r.UIStack,
			"languages":        r.Languages,
			"has_design_doc":   r.HasDesignDoc,
			"has_architecture": exists && isFile(filepath.Join(info.MainPath, "ARCHITECTURE.md")),
			"has_gates": exists && (isFile(filepath.Join(info.MainPath, ".yah.json")) ||
				isFile(filepath.Join(info.MainPath, "docs", "agent-workflow", "gates.json")) ||
				len(info.RoutineChecks) > 0),
		}
		if includeStatus && exists {
			cur := worktreeBranch(ctx, git, info.MainPath)
			if cur == "" {
				cur = "HEAD"
			}
			dirty, _ := git.Run(ctx, info.MainPath, "status", "--porcelain")
			row["current_branch"] = cur
			row["clean"] = dirty == ""
		}
		rows[i] = row
	})
	return map[string]any{
		"repos_dir":   cfg.ReposDir,
		"mount_mode":  cfg.EffectiveMountMode(),
		"prompt_mode": cfg.EffectivePromptMode(),
		"repos":       rows,
	}, nil
}

// MigrateOptions configures migrating a single-repo harness checkout into a workspace.
type MigrateOptions struct {
	Name           string
	DefaultBranch  string
	Kind           string
	WithHooks      bool
	KeepArtifacts  bool
	DryRun         bool
	TemplateRoot   string
	KnownHashes    map[string]map[string]bool
	KnownCoreSkill map[string]bool
}

// MigrateSingleRepo migrates an existing single-repo harness into a multi-repo workspace.
func MigrateSingleRepo(ctx context.Context, git core.GitRunner, workspaceRoot, sourcePath string, opts MigrateOptions) (map[string]any, error) {
	resolvedWS := resolveClean(workspaceRoot)
	source := resolveClean(expandUser(sourcePath))
	if source == resolvedWS {
		return nil, errors.New("Исходный репозиторий не может совпадать с папкой workspace.")
	}
	if !IsGitRepo(ctx, git, source) {
		return nil, fmt.Errorf("Папка не является Git-репозиторием: %s", source)
	}

	rawWT, err := git.RunRaw(ctx, source, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var wtCount int
	for _, block := range strings.Split(rawWT, "\x00\x00") {
		if strings.TrimSpace(block) != "" {
			wtCount++
		}
	}
	if wtCount > 1 {
		return nil, fmt.Errorf("В репозитории %s есть активные git worktree (%d шт.). Заверши или удали их перед миграцией.", source, wtCount-1)
	}
	dirty, err := git.Run(ctx, source, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	if dirty != "" {
		return nil, fmt.Errorf("В репозитории %s есть незакоммиченные изменения. Закоммить или убери их перед миграцией:\n%s", source, dirty)
	}

	candidateName := opts.Name
	if candidateName == "" {
		candidateName = filepath.Base(source)
	}
	repoName, err := validateRepoName(strings.ToLower(candidateName), false)
	if err != nil {
		return nil, err
	}
	branch := strings.TrimSpace(opts.DefaultBranch)
	if branch == "" {
		branch = DetectDefaultBranch(ctx, git, source)
	}

	knownHashes, coreSkills := collectKnownCoreHashes(resolvedWS, opts.TemplateRoot, opts.KnownHashes, opts.KnownCoreSkill)

	var toRemove []string
	var skippedModified []string
	keptSet := map[string]bool{}

	workflowDir := filepath.Join(source, "docs", "agent-workflow")
	if isDir(workflowDir) {
		_ = filepath.WalkDir(workflowDir, func(p string, d os.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(source, p)
			rel = filepath.ToSlash(rel)
			dig, _, _ := core.FileDigest(p)
			if knownHashes[rel][dig] {
				toRemove = append(toRemove, rel)
			} else {
				skippedModified = append(skippedModified, rel)
			}
			return nil
		})
	}

	skillsDir := filepath.Join(source, ".agents", "skills")
	if entries, err := os.ReadDir(skillsDir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			sDir := filepath.Join(skillsDir, entry.Name())
			if !coreSkills[entry.Name()] {
				rel, _ := filepath.Rel(source, sDir)
				keptSet[filepath.ToSlash(rel)+"/"] = true
				continue
			}
			_ = filepath.WalkDir(sDir, func(p string, d os.DirEntry, werr error) error {
				if werr != nil || d.IsDir() {
					return nil
				}
				rel, _ := filepath.Rel(source, p)
				rel = filepath.ToSlash(rel)
				dig, _, _ := core.FileDigest(p)
				if knownHashes[rel][dig] {
					toRemove = append(toRemove, rel)
				} else {
					skippedModified = append(skippedModified, rel)
				}
				return nil
			})
		}
	}

	agentsMD := filepath.Join(source, "AGENTS.md")
	if isFile(agentsMD) {
		dig, _, _ := core.FileDigest(agentsMD)
		if knownHashes["AGENTS.md"][dig] {
			toRemove = append(toRemove, "AGENTS.md")
		} else {
			keptSet["AGENTS.md"] = true
		}
	}
	for _, profile := range ServiceProfileFiles {
		if profile == "AGENTS.md" {
			continue
		}
		if isFile(filepath.Join(source, profile)) {
			keptSet[profile] = true
		}
	}
	sort.Strings(toRemove)
	sort.Strings(skippedModified)
	kept := make([]string, 0, len(keptSet))
	for k := range keptSet {
		kept = append(kept, k)
	}
	sort.Strings(kept)

	type artifactItem struct {
		src    string
		dst    string
		srcAbs string
		dstAbs string
		isDir  bool
	}
	var artifactsPlan []artifactItem
	for _, subdir := range []string{"docs/features", "docs/research"} {
		srcBase := filepath.Join(source, subdir)
		entries, err := os.ReadDir(srcBase)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			dstName := entry.Name()
			dst := filepath.Join(resolvedWS, subdir, dstName)
			if _, err := os.Stat(dst); err == nil {
				dstName = repoName + "--" + entry.Name()
				dst = filepath.Join(resolvedWS, subdir, dstName)
				if _, err := os.Stat(dst); err == nil {
					return nil, fmt.Errorf("Конфликт переноса артефакта: %s уже существует.", dst)
				}
			}
			srcAbs := filepath.Join(srcBase, entry.Name())
			suffix := ""
			if entry.IsDir() {
				suffix = "/"
			}
			artifactsPlan = append(artifactsPlan, artifactItem{
				src:    subdir + "/" + entry.Name() + suffix,
				dst:    subdir + "/" + dstName + suffix,
				srcAbs: srcAbs,
				dstAbs: dst,
				isDir:  entry.IsDir(),
			})
		}
	}

	hadManagedHooks := guardrails.HasManagedHooks(ctx, git, source)
	if opts.DryRun {
		moves := make([]map[string]any, len(artifactsPlan))
		for i, a := range artifactsPlan {
			moves[i] = map[string]any{"from": a.src, "to": a.dst, "keep_source": opts.KeepArtifacts}
		}
		return map[string]any{
			"dry_run":            true,
			"name":               repoName,
			"source":             source,
			"workspace":          resolvedWS,
			"default_branch":     branch,
			"remove_from_source": toRemove,
			"skipped_modified":   skippedModified,
			"kept_in_source":     kept,
			"move_to_workspace":  moves,
			"hooks_managed":      opts.WithHooks || hadManagedHooks,
		}, nil
	}

	moved := make([]map[string]any, 0, len(artifactsPlan))
	for _, item := range artifactsPlan {
		if err := os.MkdirAll(filepath.Dir(item.dstAbs), 0o755); err != nil {
			return nil, err
		}
		if item.isDir {
			if err := copyDir(item.srcAbs, item.dstAbs); err != nil {
				return nil, err
			}
			if !opts.KeepArtifacts {
				if err := os.RemoveAll(item.srcAbs); err != nil {
					return nil, err
				}
			}
		} else {
			if err := copyFile(item.srcAbs, item.dstAbs); err != nil {
				return nil, err
			}
			if !opts.KeepArtifacts {
				if err := os.Remove(item.srcAbs); err != nil {
					return nil, err
				}
			}
		}
		moved = append(moved, map[string]any{"from": item.src, "to": item.dst, "kept_in_source": opts.KeepArtifacts})
	}

	for _, rel := range toRemove {
		targetFile := filepath.Join(source, rel)
		if isFile(targetFile) {
			_ = os.Remove(targetFile)
			pruneEmptyDirs(filepath.Dir(targetFile), source)
		}
	}
	for _, relDir := range []string{"docs/features", "docs/research", "docs/agent-workflow", "docs", ".agents/skills", ".agents"} {
		cand := filepath.Join(source, relDir)
		if entries, err := os.ReadDir(cand); err == nil && len(entries) == 0 {
			_ = os.Remove(cand)
		}
	}

	reg, err := AddRepo(ctx, git, resolvedWS, source, AddRepoOptions{
		Name:          repoName,
		DefaultBranch: branch,
		Kind:          opts.Kind,
		WithHooks:     opts.WithHooks,
	})
	if err != nil {
		return nil, err
	}
	if hadManagedHooks && !opts.WithHooks {
		cfgFile := ConfigPath(resolvedWS)
		if data, err := os.ReadFile(cfgFile); err == nil {
			var raw map[string]any
			if json.Unmarshal(data, &raw) == nil {
				if reposMap, ok := raw["repos"].(map[string]any); ok {
					if entry, ok := reposMap[repoName].(map[string]any); ok {
						entry["hooks_managed"] = true
						if encoded, err := json.MarshalIndent(raw, "", "  "); err == nil {
							_ = os.WriteFile(cfgFile, append(encoded, '\n'), 0o644)
						}
					}
				}
			}
		}
	}

	return map[string]any{
		"dry_run":             false,
		"name":                repoName,
		"source":              source,
		"workspace":           resolvedWS,
		"default_branch":      branch,
		"removed_from_source": toRemove,
		"skipped_modified":    skippedModified,
		"kept_in_source":      kept,
		"moved_to_workspace":  moved,
		"registered":          reg,
	}, nil
}

func collectKnownCoreHashes(
	workspaceRoot, templateRoot string,
	extraHashes map[string]map[string]bool,
	extraCoreSkills map[string]bool,
) (map[string]map[string]bool, map[string]bool) {
	hashes := map[string]map[string]bool{}
	coreSkills := map[string]bool{}
	for k := range CoreSkillNames {
		coreSkills[k] = true
	}
	for k := range extraCoreSkills {
		coreSkills[k] = true
	}
	record := func(rel, digest string) {
		if rel == "" || digest == "" {
			return
		}
		if hashes[rel] == nil {
			hashes[rel] = map[string]bool{}
		}
		hashes[rel][digest] = true
		if strings.HasPrefix(rel, ".agents/skills/") {
			parts := strings.Split(rel, "/")
			if len(parts) >= 3 {
				coreSkills[parts[2]] = true
			}
		}
	}
	for rel, set := range extraHashes {
		for dig := range set {
			record(rel, dig)
		}
	}

	loadManifest := func(manifestPath string, recordSelf bool) {
		if !isFile(manifestPath) {
			return
		}
		if recordSelf {
			if dig, ok, _ := core.FileDigest(manifestPath); ok {
				record("docs/agent-workflow/installed-files.txt", dig)
			}
		}
		data, err := os.ReadFile(manifestPath)
		if err != nil {
			return
		}
		for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			fields := strings.SplitN(strings.TrimSpace(line), " ", 2)
			if len(fields) == 2 {
				record(strings.TrimSpace(fields[1]), strings.TrimSpace(fields[0]))
			}
		}
	}

	loadManifest(filepath.Join(workspaceRoot, "docs", "agent-workflow", "installed-files.txt"), true)
	if dig, ok, _ := core.FileDigest(filepath.Join(workspaceRoot, "AGENTS.md")); ok {
		record("AGENTS.md", dig)
	}
	if templateRoot != "" {
		tpl := resolveClean(templateRoot)
		loadManifest(filepath.Join(tpl, "project", "docs", "agent-workflow", "installed-files.txt"), true)
		loadManifest(filepath.Join(tpl, "previous-workflow.txt"), false)
		if dig, ok, _ := core.FileDigest(filepath.Join(tpl, "project", "AGENTS.md")); ok {
			record("AGENTS.md", dig)
		}
	}
	return hashes, coreSkills
}

func pruneEmptyDirs(cur, stopAt string) {
	stopResolved := resolveClean(stopAt)
	for {
		if resolveClean(cur) == stopResolved || !isDir(cur) {
			break
		}
		entries, err := os.ReadDir(cur)
		if err != nil || len(entries) > 0 {
			break
		}
		_ = os.Remove(cur)
		cur = filepath.Dir(cur)
	}
}

func copyFile(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFile(p, target)
	})
}
