package plugins

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"yah/internal/core"
)

// GitPolicyPlugin enforces project GitFlow rules (branch naming, commit messages,
// tracker ticket IDs, push & finish policies) and injects them into role prompts
// without breaking Prefix Prompt Cache.
type GitPolicyPlugin struct{}

func NewGitPolicyPlugin() *GitPolicyPlugin { return &GitPolicyPlugin{} }
func (p *GitPolicyPlugin) Name() string    { return "gitpolicy" }

func (p *GitPolicyPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnPromptStatic(15, p.addStaticPolicy)
	ctx.Hooks.OnPromptDynamic(35, p.addDynamicPolicy)
	ctx.Hooks.OnBeforeTransition(15, p.validateBeforeTransition)
	ctx.Hooks.OnPrepareDispatch(15, p.checkServices)
	ctx.Hooks.OnValidateDone(22, p.validateDone)
	return nil
}

// ResolveFeatureTicket resolves the active tracker ticket ID from FlowState,
// spec.md, or the current branch name using gitCfg.TicketPattern.
func ResolveFeatureTicket(root, slug, branch string, state *core.FlowState, gitCfg core.GitConfig) string {
	if state != nil && strings.TrimSpace(state.Ticket) != "" {
		return strings.TrimSpace(state.Ticket)
	}
	if root != "" && slug != "" {
		specPath := filepath.Join(root, "docs", "features", slug, "spec.md")
		for _, fieldName := range []string{"Тикет", "Тикет или источник требований (при наличии)"} {
			if val, err := core.Field(specPath, fieldName); err == nil {
				val = strings.TrimSpace(val)
				if val == "" || val == "…" || val == "..." || val == "-" || strings.EqualFold(val, "нет") {
					continue
				}
				if extracted := gitCfg.ExtractTicket(val); extracted != "" {
					return extracted
				}
				if gitCfg.TicketPattern == "" && !strings.ContainsAny(val, " \t/") && len(val) <= 40 {
					return val
				}
			}
		}
	}
	if extracted := gitCfg.ExtractTicket(branch); extracted != "" {
		return extracted
	}
	return ""
}

// ResolveTargetGitConfig returns the effective GitConfig for target by merging
// the root workspace config with target's local .yah.json (if any).
// target.DefaultBranch (already resolved by workspace.LoadConfig with precedence
// workspace.local.json -> <service>/.yah.json -> workspace.json -> root .yah.json -> "main")
// is preserved when non-empty so local developer overrides always win.
func ResolveTargetGitConfig(rootCfg core.GateConfig, target core.RepoTarget) (core.GitConfig, bool, error) {
	if target.IsWorkspaceRoot {
		g := rootCfg.EffectiveGit()
		if target.DefaultBranch != "" {
			g.DefaultBranch = target.DefaultBranch
		}
		return g, rootCfg.HasGitPolicy(), nil
	}
	dir := target.MainPath
	if dir == "" {
		dir = target.Path
	}
	localCfg, err := core.LoadGateConfig(dir)
	if err != nil {
		return core.GitConfig{}, false, err
	}
	merged := core.MergeGitConfig(rootCfg.Git, localCfg.Git)
	if target.DefaultBranch != "" {
		merged.DefaultBranch = target.DefaultBranch
	}
	hasPolicy := rootCfg.HasGitPolicy() || localCfg.HasGitPolicy()
	return merged, hasPolicy, nil
}

func (p *GitPolicyPlugin) addStaticPolicy(_ context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	if ev.Role != "planner" && ev.Role != "builder" && ev.Role != "reviewer" {
		return nil
	}
	if !hctx.Config.HasGitPolicy() {
		return nil
	}
	if g := hctx.Config.EffectiveGit(); len(g.Branches) > 0 {
		switch ev.Role {
		case "planner":
			ev.AddStatic("git-policy-static", 15, branchGraph(g))
		case "builder":
			if hctx.Scope == nil || !hctx.Scope.IsWorkspace() {
				ev.AddStatic("git-policy-static", 15, builderStaticPolicy(g))
			}
		}
		return nil
	}
	if hctx.Scope != nil && hctx.Scope.IsWorkspace() {
		return nil
	}
	section := formatGitPolicyBlock("GitFlow и правила коммитов проекта", hctx.Config.EffectiveGit(), ev.Role)
	ev.AddStatic("git-policy-static", 15, section)
	return nil
}

func (p *GitPolicyPlugin) addDynamicPolicy(_ context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	if ev.Role != "planner" && ev.Role != "builder" && ev.Role != "reviewer" {
		return nil
	}
	rootGit := hctx.Config.EffectiveGit()
	ticket := strings.TrimSpace(ev.Ticket)
	if ticket == "" {
		ticket = ResolveFeatureTicket(hctx.Root, ev.Slug, ev.Branch, ev.State, rootGit)
	}

	if hctx.Scope != nil && hctx.Scope.IsWorkspace() {
		var blocks []string
		legacy := false
		targets := hctx.Scope.Targets(ev.State, nil, "", "")
		if len(targets) == 0 && len(rootGit.Branches) > 0 {
			if ev.Role == "planner" && ev.State != nil {
				line := taskLine(ev.Role, rootGit, ev.Branch, ev.State.WorkType, ev.State.TargetBranch, ticket, false)
				if len(ev.State.RepoTargets) > 0 {
					keys := make([]string, 0, len(ev.State.RepoTargets))
					for k := range ev.State.RepoTargets {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					pairs := make([]string, 0, len(keys))
					for _, k := range keys {
						pairs = append(pairs, k+"="+ev.State.RepoTargets[k])
					}
					line += " targets=" + strings.Join(pairs, ",")
				}
				ev.AddDynamic("git-policy-dynamic", 35, line)
			}
			return nil
		}
		if len(targets) == 0 && hctx.Config.HasGitPolicy() {
			legacy = true
			blocks = append(blocks, formatGitPolicyBlock("GitFlow и правила коммитов workspace", rootGit, ev.Role))
		}
		for _, t := range targets {
			g, hasPolicy, err := ResolveTargetGitConfig(hctx.Config, t)
			if err != nil {
				return err
			}
			if !hasPolicy && t.TargetBranch == "" {
				continue
			}
			if len(g.Branches) > 0 || t.TargetBranch != "" {
				blocks = append(blocks, t.Name+" "+taskLine(ev.Role, g, t.Branch, t.WorkType, t.EffectiveTarget(), ticket, false))
				continue
			}
			legacy = true
			blocks = append(blocks, formatGitPolicyBlock(fmt.Sprintf("GitFlow и правила коммитов (`%s`)", t.Name), g, ev.Role))
		}
		if legacy && ticket != "" {
			blocks = append(blocks, "Тикет "+ticket)
		}
		if len(blocks) > 0 {
			ev.AddDynamic("git-policy-dynamic", 35, strings.Join(blocks, "\n"))
		}
		return nil
	}

	if len(rootGit.Branches) > 0 || ev.State != nil && ev.State.TargetBranch != "" {
		var key, target string
		if ev.State != nil {
			key, target = ev.State.WorkType, ev.State.TargetBranch
		}
		if line := taskLine(ev.Role, rootGit, ev.Branch, key, target, ticket, len(rootGit.Branches) > 0); line != "" {
			ev.AddDynamic("git-policy-dynamic", 35, line)
		}
		return nil
	}
	if ticket != "" {
		ev.AddDynamic("git-ticket", 35, fmt.Sprintf("ID задачи (тикет): `%s` (используй его в ветке и коммитах согласно правилам проекта).", ticket))
	}
	return nil
}

func formatGitPolicyBlock(heading string, g core.GitConfig, role string) string {
	var lines []string
	lines = append(lines, "## "+heading, "- FLOW sync: git "+g.SyncStrategy+".")
	lines = append(lines, fmt.Sprintf("- Основная ветка интеграции: `%s`.", g.DefaultBranch))
	if len(g.ProtectedBranches) > 0 {
		lines = append(lines, fmt.Sprintf("- Защищённые ветки: `%s`.", strings.Join(g.EffectiveProtectedBranches(), "`, `")))
	}
	if g.BranchTemplate != "" && g.BranchTemplate != "feature/{slug}" {
		lines = append(lines, fmt.Sprintf("- Шаблон ветки фичи: `%s`.", g.BranchTemplate))
	}
	if g.BranchPattern != "" {
		lines = append(lines, fmt.Sprintf("- Обязательный формат имени ветки (regex): `%s`.", g.BranchPattern))
	}
	if g.TicketPattern != "" {
		var reqs []string
		if g.RequireTicketInBranch {
			reqs = append(reqs, "в ветке")
		}
		if g.RequireTicketInCommit {
			reqs = append(reqs, "в каждом коммите")
		}
		reqSuffix := ""
		if len(reqs) > 0 {
			reqSuffix = " (обязателен " + strings.Join(reqs, " и ") + ")"
		}
		lines = append(lines, fmt.Sprintf("- Формат ID задачи (тикета): `%s`%s.", g.TicketPattern, reqSuffix))
	} else if g.RequireTicketInBranch || g.RequireTicketInCommit {
		lines = append(lines, "- Обязателен ID задачи из трекера в ветке/коммитах.")
	}
	if pat := g.EffectiveCommitPattern(); pat != "" {
		presetLabel := ""
		if g.CommitPreset != "" && g.CommitPattern == "" {
			presetLabel = fmt.Sprintf(" (пресет `%s`)", g.CommitPreset)
		}
		lines = append(lines, fmt.Sprintf("- Обязательный формат коммит-сообщений%s: `%s`.", presetLabel, pat))
	}
	if g.CommitExample != "" {
		lines = append(lines, fmt.Sprintf("- Пример коммита: `%s`.", g.CommitExample))
	}
	switch g.PushPolicy {
	case "deny":
		lines = append(lines, "- Политика `git push`: запрещён (`deny`).")
	case "feature-only":
		lines = append(lines, "- Политика `git push`: разрешён только в ветки фич (`feature-only`), пуш в защищённые ветки заблокирован.")
	case "allow":
		lines = append(lines, "- Политика `git push`: разрешён (`allow`).")
	}
	if role == "planner" || role == "builder" {
		switch g.FinishMode {
		case "pr":
			pr := g.EffectivePR()
			var flags []string
			if pr.Draft {
				flags = append(flags, "draft")
			}
			if pr.Squash {
				flags = append(flags, "squash")
			}
			if pr.DeleteBranch {
				flags = append(flags, "delete-branch")
			}
			if pr.AutoMerge {
				flags = append(flags, "auto-merge")
			}
			extra := ""
			if len(flags) > 0 {
				extra = " (" + strings.Join(flags, ", ") + ")"
			}
			lines = append(lines, fmt.Sprintf("- Завершение фичи (`FLOW finish`): пуш в `%s` и создание PR/MR в `%s`%s.", g.Remote, g.DefaultBranch, extra))
		case "manual":
			lines = append(lines, "- Завершение фичи (`FLOW finish`): ручной режим (`manual`, без локального слияния и автопуша).")
		default:
			lines = append(lines, fmt.Sprintf("- Завершение фичи (`FLOW finish`): локальное слияние в `%s` (стратегия `%s`).", g.DefaultBranch, g.MergeStrategy))
		}
	}
	if g.RulesNote != "" {
		lines = append(lines, "- Примечание: "+g.RulesNote)
	}
	return strings.Join(lines, "\n")
}

func (p *GitPolicyPlugin) validateBeforeTransition(_ context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if ev.Action != "build" && ev.Action != "fix" && ev.Action != "sync" {
		return nil
	}
	g := hctx.Config.EffectiveGit()
	ticket := strings.TrimSpace(ev.Ticket)
	if ticket == "" {
		ticket = ResolveFeatureTicket(hctx.Root, ev.Slug, ev.Branch, ev.State, g)
		if ticket != "" && ev.State != nil && ev.State.Ticket == "" {
			ev.State.Ticket = ticket
		}
	}
	if ev.State != nil {
		g = g.ForTask(ev.State.WorkType)
	}
	return CheckBranchPolicy(ev.Branch, ticket, g, "")
}

func (p *GitPolicyPlugin) validateDone(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if ev.FromStage == "reviewing" {
		return nil
	}
	targets := hctx.Scope.Targets(ev.State, ev.EndMap, ev.BaseSHA, ev.EndSHA)
	if len(targets) == 0 {
		return nil
	}
	rootGit := hctx.Config.EffectiveGit()
	sharedTicket := ResolveFeatureTicket(hctx.Root, ev.Slug, ev.Branch, ev.State, rootGit)
	if sharedTicket != "" && ev.State != nil && ev.State.Ticket == "" {
		ev.State.Ticket = sharedTicket
	}

	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func(idx int, target core.RepoTarget) {
			defer wg.Done()
			g, hasPolicy, err := ResolveTargetGitConfig(hctx.Config, target)
			if err != nil {
				errs[idx] = err
				return
			}
			if !hasPolicy {
				return
			}
			branch, err := hctx.Git.Run(ctx, target.Path, "branch", "--show-current")
			if err != nil {
				errs[idx] = err
				return
			}
			ticket := sharedTicket
			if ticket == "" {
				ticket = g.ExtractTicket(branch)
			}
			label := ""
			if hctx.Scope.IsWorkspace() {
				label = target.Name
			}
			if target.WorkType != "" {
				g = g.ForTask(target.WorkType)
			} else if ev.State != nil && ev.State.WorkType != "" {
				g = g.ForTask(ev.State.WorkType)
			}
			errs[idx] = CheckGitPolicyForRepo(ctx, hctx.Git, target.Path, label, branch, target.BaseSHA, target.EndSHA, ticket, g)
		}(i, t)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// CheckGitPolicy runs branch & commit policy checks for a standalone repo (used by `yah gates check`).
func CheckGitPolicy(ctx context.Context, git core.GitRunner, root, baseSHA, endSHA string) error {
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return err
	}
	if !cfg.HasGitPolicy() {
		return nil
	}
	g := cfg.EffectiveGit()
	branch, err := git.Run(ctx, root, "branch", "--show-current")
	if err != nil {
		return err
	}
	for _, key := range g.BranchKeys() {
		if g.Branches[key].Into != "" && g.Branches[key].Matches(key, branch) {
			g = g.ForTask(key)
			break
		}
	}
	ticket := g.ExtractTicket(branch)
	return CheckGitPolicyForRepo(ctx, git, root, "", branch, baseSHA, endSHA, ticket, g)
}

// CheckBranchPolicy validates branch name against branch_pattern and require_ticket_in_branch.
func CheckBranchPolicy(branch, ticket string, g core.GitConfig, label string) error {
	if err := g.ValidateTicket(ticket); err != nil {
		return err
	}
	branch = strings.TrimSpace(branch)
	if branch == "" || branch == "HEAD" {
		if g.RequireTicketInBranch || g.BranchPattern != "" {
			return fmt.Errorf("git-policy: требуется именованная ветка")
		}
		return nil
	}
	prefix := ""
	if label != "" {
		prefix = fmt.Sprintf("[%s] ", label)
	}
	if g.BranchPattern != "" {
		pat := expandTicketInPattern(g.BranchPattern, ticket, g.TicketPattern)
		rx, err := regexp.Compile(pat)
		if err != nil {
			return fmt.Errorf("%sНекорректный regex в git.branch_pattern (%s): %w", prefix, g.BranchPattern, err)
		}
		if !rx.MatchString(branch) {
			return fmt.Errorf("%sГейт git-policy: имя ветки «%s» не соответствует шаблону `%s`.", prefix, branch, g.BranchPattern)
		}
	}
	if g.RequireTicketInBranch {
		if ticket != "" {
			if !containsTicket(branch, ticket) {
				return fmt.Errorf("%sГейт git-policy: в имени ветки «%s» должен быть ID задачи `%s`.", prefix, branch, ticket)
			}
		} else if g.TicketPattern != "" {
			if g.ExtractTicket(branch) == "" {
				return fmt.Errorf("%sГейт git-policy: имя ветки «%s» должно содержать ID задачи по формату `%s`.", prefix, branch, g.TicketPattern)
			}
		} else {
			return fmt.Errorf("%sГейт git-policy: требуется ID задачи в имени ветки «%s» (задай --ticket или git.ticket_pattern).", prefix, branch)
		}
	}
	return nil
}

// CheckGitPolicyForRepo validates branch name and every non-merge commit in baseSHA..endSHA.
func CheckGitPolicyForRepo(
	ctx context.Context,
	git core.GitRunner,
	repoPath, label, branch, baseSHA, endSHA, ticket string,
	g core.GitConfig,
) error {
	if err := CheckBranchPolicy(branch, ticket, g, label); err != nil {
		return err
	}
	commitPat := g.EffectiveCommitPattern()
	if (commitPat == "" && !g.RequireTicketInCommit) || baseSHA == "" || endSHA == "" {
		return nil
	}
	prefix := ""
	if label != "" {
		prefix = fmt.Sprintf("[%s] ", label)
	}
	var commitRx *regexp.Regexp
	if commitPat != "" {
		expanded := expandTicketInPattern(commitPat, ticket, g.TicketPattern)
		var err error
		commitRx, err = regexp.Compile(expanded)
		if err != nil {
			return fmt.Errorf("%sНекорректный regex в git.commit_pattern (%s): %w", prefix, commitPat, err)
		}
	}

	raw, err := git.RunRaw(ctx, repoPath, "log", "--no-merges", "--format=%H\t%s", baseSHA+".."+endSHA)
	if err != nil {
		return err
	}
	var violations []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 {
			continue
		}
		sha := shortSHA(parts[0])
		subject := parts[1]

		var reasons []string
		if commitRx != nil && !commitRx.MatchString(subject) {
			reasons = append(reasons, fmt.Sprintf("не соответствует `%s`", commitPat))
		}
		if g.RequireTicketInCommit {
			if ticket != "" {
				if !containsTicket(subject, ticket) {
					reasons = append(reasons, fmt.Sprintf("нет ID задачи `%s`", ticket))
				}
			} else if g.TicketPattern != "" {
				if g.ExtractTicket(subject) == "" {
					reasons = append(reasons, fmt.Sprintf("нет ID задачи по `%s`", g.TicketPattern))
				}
			} else {
				reasons = append(reasons, "не указан ID задачи (задай --ticket или git.ticket_pattern)")
			}
		}
		if len(reasons) > 0 {
			violations = append(violations, fmt.Sprintf("  - %s %q (%s)", sha, subject, strings.Join(reasons, "; ")))
		}
	}
	if len(violations) > 0 {
		if len(violations) > 5 {
			violations = append(violations[:5], fmt.Sprintf("  - … и ещё %d", len(violations)-5))
		}
		hint := ""
		if g.CommitExample != "" {
			hint = fmt.Sprintf("\nПример корректного сообщения: `%s`.", g.CommitExample)
		}
		return fmt.Errorf("%sГейт git-policy: коммиты не соответствуют правилам проекта:\n%s%s", prefix, strings.Join(violations, "\n"), hint)
	}
	return nil
}

func expandTicketInPattern(pattern, ticket, ticketPattern string) string {
	if !strings.Contains(pattern, "{ticket}") {
		return pattern
	}
	if strings.TrimSpace(ticket) != "" {
		return strings.ReplaceAll(pattern, "{ticket}", regexp.QuoteMeta(strings.TrimSpace(ticket)))
	}
	if strings.TrimSpace(ticketPattern) != "" {
		return strings.ReplaceAll(pattern, "{ticket}", "("+strings.TrimSpace(ticketPattern)+")")
	}
	return pattern
}

func containsTicket(value, ticket string) bool {
	ok, _ := regexp.MatchString(`(^|[^[:alnum:]])`+regexp.QuoteMeta(ticket)+`($|[^[:alnum:]])`, value)
	return ok
}

func (p *GitPolicyPlugin) checkServices(_ context.Context, h *core.Context, ev *core.TransitionEvent) error {
	if ev.Role != "builder" || !h.Scope.IsWorkspace() {
		return nil
	}
	for _, t := range h.Scope.Targets(ev.State, nil, "", "") {
		if t.IsWorkspaceRoot {
			continue
		}
		g, active, err := ResolveTargetGitConfig(h.Config, t)
		if err != nil {
			return err
		}
		if !active {
			continue
		}
		branch := ev.State.Repos[t.Name].Branch
		if err := CheckBranchPolicy(branch, ev.State.Ticket, g.ForTask(ev.State.Repos[t.Name].WorkType), t.Name); err != nil {
			return err
		}
		ev.DispatchTask += fmt.Sprintf(" В %s используй ветку %s.", t.Name, branch)
	}
	return nil
}

func branchGraph(g core.GitConfig) string {
	var edges []string
	for _, key := range g.BranchKeys() {
		b := g.Branches[key]
		if b.Into != "" {
			edges = append(edges, key+" → "+g.Branches[b.Into].Name(b.Into))
		}
		if len(b.MergeTo) > 0 {
			edges = append(edges, b.Name(key)+" → "+strings.Join(b.MergeTo, ","))
		}
	}
	return strings.Join(edges, " · ")
}

func builderStaticPolicy(g core.GitConfig) string {
	line := "Без прямых коммитов и push в защищённые ветки."
	format := strings.TrimSpace(g.CommitPattern)
	if format == "" {
		format = strings.TrimSpace(g.CommitPreset)
	}
	if format != "" {
		line += " Коммиты " + format + "."
	}
	if g.RequireTicketInCommit {
		line += " В сообщениях коммитов указывай ID задачи."
	}
	if ex := strings.TrimSpace(g.CommitExample); ex != "" {
		line += " Пример: " + ex + "."
	}
	if note := strings.TrimSpace(g.RulesNote); note != "" {
		line += " " + note
	}
	return line
}

func taskLine(role string, g core.GitConfig, branch, key, target, ticket string, staticSplit bool) string {
	if target == "" {
		target = g.DefaultBranch
	}
	if key == "" {
		key = g.DefaultType()
	}
	switch role {
	case "planner":
		line := fmt.Sprintf("work_type=%s target_branch=%s", key, target)
		if ticket != "" {
			line += " ticket=" + ticket
		}
		return line
	case "reviewer":
		return branch + " → " + target
	case "builder":
		needTicket := (g.RequireTicketInCommit || strings.Contains(g.CommitPattern, "{ticket}")) && ticket != ""
		if staticSplit {
			if needTicket {
				return fmt.Sprintf("%s (тикет: %s)", branch, ticket)
			}
			return branch
		}
		line := branch + ". " + builderStaticPolicy(g)
		if needTicket {
			line += " Тикет " + ticket + "."
		}
		return line
	}
	return ""
}
