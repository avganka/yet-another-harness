package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"yah/internal/core"
	"yah/internal/workspace"
)

// DomainPacksPlugin unifies domain pack prompt lenses (backend, frontend, ios, android,
// devops, plus custom project packs in docs/agent-workflow/packs/<name>.md) and domain
// pack skills:
//   - PromptStatic (15): role-specific checklist sections for active packs (sorted, no slug -> Prefix Prompt Cache preserved)
//   - PromptStatic (25/30): compact domain skill hints (multi-repo) or active domain SKILL.md via core.PackSkill (without references/)
//   - PromptDynamic (40): disk-dependent frontend facts (detected UI stack, DESIGN.md, browser tools, local skills)
type DomainPacksPlugin struct {
	FallbackReadDoc func(rel string) (string, bool)

	mu      sync.Mutex
	lastEv  *core.PromptEvent
	lastRes packResolution
}

func NewDomainPacksPlugin(fallback func(string) (string, bool)) *DomainPacksPlugin {
	return &DomainPacksPlugin{FallbackReadDoc: fallback}
}

func (p *DomainPacksPlugin) Name() string { return "domainpacks" }

func (p *DomainPacksPlugin) Apply(ctx *core.Context) error {
	// Combine static domain packs (prio 15) and static UI skill (prio 25/30) in one handler
	// and cache resolution for PromptDynamic (prio 40), avoiding 3x redundant disk/index scans.
	ctx.Hooks.OnPromptStatic(15, p.addStaticSections)
	ctx.Hooks.OnPromptDynamic(40, p.addDynamicUIContext)
	return nil
}

type packResolution struct {
	packs             []string
	hasExplicitChoice bool
	feTargets         []frontendTarget
	isWS              bool
	compactWS         bool
	totalFrontend     int
	totalBackend      int
}

type frontendTarget struct {
	name       string
	location   string
	info       workspace.RepoKindInfo
	skills     []string
	localPaths []string
}

func isDispatchedRole(role string) bool {
	return role == "builder" || role == "reviewer"
}

func (p *DomainPacksPlugin) resolveCached(ctx context.Context, hctx *core.Context, ev *core.PromptEvent, consume bool) (packResolution, error) {
	p.mu.Lock()
	if p.lastEv == ev {
		res := p.lastRes
		if consume {
			p.lastEv = nil
			p.lastRes = packResolution{}
		}
		p.mu.Unlock()
		return res, nil
	}
	p.mu.Unlock()

	res, err := resolvePacksAndFrontend(ctx, hctx, ev)
	if err != nil {
		return res, err
	}
	if !consume {
		p.mu.Lock()
		p.lastEv = ev
		p.lastRes = res
		p.mu.Unlock()
	}
	return res, nil
}

func resolvePacksAndFrontend(ctx context.Context, hctx *core.Context, ev *core.PromptEvent) (packResolution, error) {
	var statePacks []string
	if ev.State != nil {
		statePacks = ev.State.Packs
	}
	explicit := core.MergePacks(ev.Packs, statePacks)
	configuredExplicit := hctx.Config.HasPacks && !core.IsAutoPacks(hctx.Config.Packs)
	hasExplicitChoice := len(explicit) > 0 || configuredExplicit

	isWS := workspace.IsWorkspace(hctx.Root)
	if isWS {
		return resolveWorkspacePacks(ctx, hctx, ev, explicit, configuredExplicit, hasExplicitChoice)
	}
	return resolveSingleRepoPacks(hctx, explicit, configuredExplicit, hasExplicitChoice), nil
}

func resolveWorkspacePacks(
	ctx context.Context,
	hctx *core.Context,
	ev *core.PromptEvent,
	explicit []string,
	configuredExplicit bool,
	hasExplicitChoice bool,
) (packResolution, error) {
	cfg, loadErr := workspace.LoadConfig(ctx, hctx.Git, hctx.Root)
	if loadErr != nil {
		return packResolution{isWS: true}, loadErr
	}
	compactWS := cfg.EffectivePromptMode() == "compact"
	idx, idxErr := workspace.LoadOrBuildIndex(ctx, hctx.Git, hctx.Root, cfg)
	if idxErr != nil {
		return packResolution{isWS: true, compactWS: compactWS}, idxErr
	}
	totalFrontend, _ := workspace.FrontendBackendCounts(idx)
	totalBackend := 0
	for _, r := range idx.Repos {
		if core.HasPack(r.Packs, "backend") || r.Kind == "backend" {
			totalBackend++
		}
	}

	dispatched := isDispatchedRole(ev.Role)
	var names []string
	if dispatched {
		if ev.State != nil {
			for n := range ev.State.Repos {
				if n != workspace.WorkspaceRepoName {
					if _, ok := cfg.Repos[n]; ok {
						names = append(names, n)
					}
				}
			}
		}
	} else if !compactWS {
		for n := range cfg.Repos {
			names = append(names, n)
		}
	}
	sort.Strings(names)

	var repoPacks []string
	for _, name := range names {
		if r, ok := idx.Repos[name]; ok {
			repoPacks = append(repoPacks, r.Packs...)
		}
	}

	var activePacks []string
	switch {
	case dispatched:
		activePacks = core.MergePacks(explicit, repoPacks)
		if len(activePacks) == 0 && configuredExplicit {
			activePacks = core.MergePacks(hctx.Config.Packs)
		}
	case len(explicit) > 0:
		activePacks = explicit
	case configuredExplicit:
		activePacks = core.MergePacks(hctx.Config.Packs)
	case !compactWS:
		activePacks = core.MergePacks(repoPacks)
	}

	var targets []frontendTarget
	if core.HasPack(activePacks, "frontend") {
		targets = collectWorkspaceFrontendTargets(hctx.Root, cfg, idx, names, ev, dispatched)
	}

	return packResolution{
		packs:             activePacks,
		hasExplicitChoice: hasExplicitChoice,
		feTargets:         targets,
		isWS:              true,
		compactWS:         compactWS,
		totalFrontend:     totalFrontend,
		totalBackend:      totalBackend,
	}, nil
}

func collectWorkspaceFrontendTargets(
	root string,
	cfg workspace.Config,
	idx workspace.Index,
	names []string,
	ev *core.PromptEvent,
	dispatched bool,
) []frontendTarget {
	var targets []frontendTarget
	for _, name := range names {
		r, ok := idx.Repos[name]
		if !ok || (!r.IsFrontend && !core.HasPack(r.Packs, "frontend")) {
			continue
		}
		loc := fmt.Sprintf("%s/%s", cfg.ReposDir, name)
		if !dispatched && (ev.NoWorktree || cfg.EffectiveMountMode() == "lazy") {
			if _, statErr := os.Stat(filepath.Join(root, cfg.ReposDir, name, ".git")); statErr != nil {
				loc = r.MainPath
			}
		}
		var localSkillPaths []string
		if len(r.SyncedSkills) == 0 && len(r.LocalSkills) > 0 {
			for _, sk := range r.LocalSkills {
				localSkillPaths = append(localSkillPaths, fmt.Sprintf("%s/.agents/skills/%s/SKILL.md", loc, sk))
			}
		}
		targets = append(targets, frontendTarget{
			name:     name,
			location: loc,
			info: workspace.RepoKindInfo{
				Kind:         r.Kind,
				IsFrontend:   true,
				Packs:        r.Packs,
				UIStack:      r.UIStack,
				BrowserTools: r.BrowserTools,
				HasDesignDoc: r.HasDesignDoc,
			},
			skills:     r.SyncedSkills,
			localPaths: localSkillPaths,
		})
	}
	return targets
}

func resolveSingleRepoPacks(
	hctx *core.Context,
	explicit []string,
	configuredExplicit bool,
	hasExplicitChoice bool,
) packResolution {
	det, detErr := workspace.DetectRepoKind(hctx.Root, "")
	var activePacks []string
	switch {
	case len(explicit) > 0:
		activePacks = explicit
	case configuredExplicit:
		activePacks = core.MergePacks(hctx.Config.Packs)
	case detErr == nil:
		activePacks = core.MergePacks(det.Packs)
	}

	var targets []frontendTarget
	totalFrontend := 0
	if core.HasPack(activePacks, "frontend") {
		info := det
		info.IsFrontend = true
		if info.Kind == "" || info.Kind == "service" {
			info.Kind = "frontend"
		}
		targets = append(targets, frontendTarget{
			location: ".",
			info:     info,
			skills:   workspace.ListCustomSkills(hctx.Root),
		})
		totalFrontend = 1
	}

	totalBackend := 0
	if core.HasPack(activePacks, "backend") {
		totalBackend = 1
	}

	return packResolution{
		packs:             activePacks,
		hasExplicitChoice: hasExplicitChoice,
		feTargets:         targets,
		isWS:              false,
		compactWS:         false,
		totalFrontend:     totalFrontend,
		totalBackend:      totalBackend,
	}
}

func (p *DomainPacksPlugin) readLocalOrEmbedded(root, rel string) (string, bool) {
	localPath := filepath.Join(root, filepath.FromSlash(rel))
	if data, err := os.ReadFile(localPath); err == nil {
		return strings.TrimSpace(string(data)), true
	}
	if p.FallbackReadDoc != nil {
		if text, ok := p.FallbackReadDoc(rel); ok {
			return strings.TrimSpace(text), true
		}
	}
	return "", false
}

func (p *DomainPacksPlugin) addStaticSections(ctx context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	res, err := p.resolveCached(ctx, hctx, ev, false)
	if err != nil {
		return err
	}

	// 1. Domain pack role-specific checklists (priority 15).
	if len(res.packs) > 0 {
		var blocks []string
		for _, pack := range res.packs {
			doc, ok := p.readLocalOrEmbedded(hctx.Root, "docs/agent-workflow/packs/"+pack+".md")
			if !ok {
				if !core.IsBuiltinPack(pack) {
					return fmt.Errorf("не найден доменный пак %q: создай файл docs/agent-workflow/packs/%s.md", pack, pack)
				}
				continue
			}
			section := core.ExtractPackSection(doc, ev.Role)
			if section == "" {
				continue
			}
			scopeLine := extractPackScopeLine(doc)
			header := fmt.Sprintf("### Пак `%s`", pack)
			if scopeLine != "" {
				header += " — " + scopeLine
			}
			blocks = append(blocks, header+"\n"+section)
		}
		if len(blocks) > 0 {
			ev.AddStatic("domain-packs", 15, "## Доменные паки\n"+strings.Join(blocks, "\n\n"))
		}
	}

	// 2. Compact workspace domain skill hints (priority 25) or active domain SKILL.md (priority 30).
	if res.isWS && res.compactWS && !res.hasExplicitChoice && !isDispatchedRole(ev.Role) {
		if res.totalFrontend > 0 {
			if ev.Role == "planner" {
				ev.AddStatic("frontend-ui-compact", 25, fmt.Sprintf(
					"## Фронтенд и UI-контекст\nВ workspace зарегистрировано %d frontend-сервисов. Если задача затрагивает frontend — уточни его стек и наличие `DESIGN.md` через `yah workspace info <name>` и прочитай `.agents/skills/ui-design/SKILL.md` (или `yah doc ui-design`); визуальные варианты/прототип до кода готовь только по явному согласию пользователя, а на `ready`/`accepted` предлагай превью через `FLOW preview`.",
					res.totalFrontend,
				))
			} else {
				ev.AddStatic("frontend-ui-compact", 25, fmt.Sprintf(
					"## Фронтенд и UI-контекст\nВ workspace зарегистрировано %d frontend-сервисов. Если исследование затрагивает frontend — уточни его стек и `DESIGN.md` через `yah workspace info <name>`.",
					res.totalFrontend,
				))
			}
		}
		if res.totalBackend > 0 {
			ev.AddStatic("backend-safety-compact", 26, fmt.Sprintf(
				"## Бэкенд-контекст\nВ workspace зарегистрировано %d backend-сервисов. Если задача затрагивает backend — уточни контракты и инварианты сервиса через `yah workspace info <name>` и прочитай `.agents/skills/backend-safety/SKILL.md` (или `yah doc backend-safety`).",
				res.totalBackend,
			))
		}
		return nil
	}

	if ev.Role == "researcher" || len(res.packs) == 0 {
		return nil
	}
	// In multi-repo Planner without an explicit pack choice, keep it lightweight until affected repos are known.
	if res.isWS && ev.Role == "planner" && !res.hasExplicitChoice {
		return nil
	}

	seenSkill := map[string]bool{}
	var skillNames []string
	for _, pack := range res.packs {
		skill, ok := core.PackSkill(pack)
		if !ok || seenSkill[skill] {
			continue
		}
		seenSkill[skill] = true
		skillNames = append(skillNames, skill)
	}
	sort.Strings(skillNames)

	var skillBlocks []string
	for _, skill := range skillNames {
		if skillText, ok := p.readLocalOrEmbedded(hctx.Root, ".agents/skills/"+skill+"/SKILL.md"); ok && skillText != "" {
			skillBlocks = append(skillBlocks, "--- "+skill+"/SKILL.md ---\n"+skillText)
		}
	}
	if len(skillBlocks) > 0 {
		ev.AddStatic("domain-pack-skills", 30, strings.Join(skillBlocks, "\n\n"))
	}
	return nil
}

// extractPackScopeLine extracts the first non-empty prose line between `# Title` and the first `## ` heading.
func extractPackScopeLine(doc string) string {
	for _, raw := range strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "# ") {
			continue
		}
		if strings.HasPrefix(line, "## ") {
			return ""
		}
		return line
	}
	return ""
}

func (p *DomainPacksPlugin) addDynamicUIContext(ctx context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	res, err := p.resolveCached(ctx, hctx, ev, true)
	if err != nil {
		return err
	}
	if res.isWS && res.compactWS && !isDispatchedRole(ev.Role) {
		return nil
	}
	if len(res.feTargets) == 0 {
		return nil
	}
	lines := []string{"## Фронтенд и UI-контекст"}
	seenSkill := map[string]bool{}
	var allLocalSkills []string
	var allLocalPaths []string
	for _, item := range res.feTargets {
		det := item.info
		stack := strings.Join(det.UIStack, ", ")
		if stack == "" {
			stack = "UI"
		}
		designNote := "DESIGN.md отсутствует"
		if det.HasDesignDoc {
			designNote = "DESIGN.md найден"
		}
		browserNote := ""
		if len(det.BrowserTools) > 0 {
			browserNote = ", браузерные инструменты: " + strings.Join(det.BrowserTools, ", ")
		}
		if item.name != "" {
			lines = append(lines, fmt.Sprintf("- Фронтовый сервис `%s` (`%s`): стек %s; %s%s.", item.name, item.location, stack, designNote, browserNote))
		} else {
			lines = append(lines, fmt.Sprintf("- Репозиторий распознан как фронтенд: стек %s; %s%s.", stack, designNote, browserNote))
		}
		for _, sk := range item.skills {
			if !seenSkill[sk] {
				seenSkill[sk] = true
				allLocalSkills = append(allLocalSkills, sk)
			}
		}
		for _, lp := range item.localPaths {
			if !seenSkill[lp] {
				seenSkill[lp] = true
				allLocalPaths = append(allLocalPaths, lp)
			}
		}
	}
	if len(allLocalSkills) > 0 {
		wrapped := make([]string, len(allLocalSkills))
		for i, s := range allLocalSkills {
			wrapped[i] = fmt.Sprintf("`.agents/skills/%s/SKILL.md` (`$%s`)", s, s)
		}
		lines = append(lines, "- Локальные скиллы веб-сервиса (прочитай релевантные): "+strings.Join(wrapped, ", ")+".")
	}
	if len(allLocalPaths) > 0 {
		wrapped := make([]string, len(allLocalPaths))
		for i, p := range allLocalPaths {
			wrapped[i] = "`" + p + "`"
		}
		lines = append(lines, "- Локальные скиллы в репозиториях сервиса (прочитай релевантные): "+strings.Join(wrapped, ", ")+".")
	}

	ev.AddDynamic("frontend-ui-context", 40, strings.Join(lines, "\n"))
	return nil
}
