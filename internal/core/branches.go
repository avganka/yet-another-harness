package core

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

type BranchConfig struct {
	Branch        string   `json:"branch,omitempty"`
	Into          string   `json:"into,omitempty"`
	From          string   `json:"from,omitempty"`
	MergeTo       []string `json:"merge_to,omitempty"`
	Backport      []string `json:"backport,omitempty"`
	Tags          string   `json:"tags,omitempty"`
	Push          string   `json:"push,omitempty"`
	Default       bool     `json:"default,omitempty"`
	Protected     *bool    `json:"protected,omitempty"`
	BranchPattern string   `json:"branch_pattern,omitempty"`
}

func (b BranchConfig) Name(key string) string {
	if b.Branch != "" {
		return b.Branch
	}
	return key
}

func (b BranchConfig) Pattern(key string) string {
	if b.Into == "" {
		return b.Name(key)
	}
	return (GitConfig{BranchTemplate: b.Name(key)}).RenderBranchName("*", "*")
}

// Include the separator-free form when the ticket is optional.
func (b BranchConfig) Patterns(key string) []string {
	patterns := []string{b.Pattern(key)}
	if b.Into != "" && strings.Contains(b.Branch, "{ticket}") {
		patterns = append(patterns, (GitConfig{BranchTemplate: b.Branch}).RenderBranchName("*", ""))
	}
	return patterns
}
func (b BranchConfig) Matches(key, branch string) bool {
	for _, pattern := range b.Patterns(key) {
		if matches(pattern, branch) {
			return true
		}
	}
	return false
}

func (b BranchConfig) IsProtected() bool {
	if b.Protected != nil {
		return *b.Protected
	}
	return b.Into == ""
}

func matches(pattern, branch string) bool {
	expr := strings.NewReplacer(`\*`, ".*", `\?`, ".").Replace(regexp.QuoteMeta(pattern))
	ok, _ := regexp.MatchString("^"+expr+"$", branch)
	return ok
}

func (g GitConfig) BranchKeys() []string { return slices.Sorted(maps.Keys(g.Branches)) }

func (g GitConfig) DefaultType() string {
	var only string
	for k, b := range g.Branches {
		if b.Into != "" {
			if b.Default {
				return k
			}
			only = k
		}
	}
	return only
}

func (g GitConfig) validateBranches() error {
	tasks, defaults := 0, 0
	for _, k := range g.BranchKeys() {
		b := g.Branches[k]
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("git.branches: пустое имя роли")
		}
		if b.Push != "" && b.Push != "allow" && b.Push != "deny" {
			return fmt.Errorf("git.branches.%s.push: ожидается allow или deny", k)
		}
		if b.Into != "" {
			tasks++
			if b.Default {
				defaults++
			}
			if !strings.Contains(b.Name(k), "{slug}") || b.From != "" || len(b.MergeTo) > 0 || b.Tags != "" {
				return fmt.Errorf("git.branches.%s: задача требует шаблон с {slug}, без from/merge_to/tags", k)
			}
			if _, err := regexp.Compile(strings.ReplaceAll(b.BranchPattern, "{ticket}", "ID")); err != nil {
				return fmt.Errorf("git.branches.%s.branch_pattern: %w", k, err)
			}
		} else if b.Default || len(b.Backport) > 0 || b.BranchPattern != "" || strings.Contains(b.Name(k), "{slug}") || strings.Contains(b.Name(k), "{ticket}") {
			return fmt.Errorf("git.branches.%s: поля задачи требуют into", k)
		}
		refs := slices.Concat(b.MergeTo, b.Backport)
		if b.From != "" {
			refs = append(refs, b.From)
		}
		if b.Into != "" {
			refs = append(refs, b.Into)
		}
		for _, ref := range refs {
			if dest, ok := g.Branches[ref]; !ok || dest.Into != "" {
				return fmt.Errorf("git.branches.%s: неизвестная роль проектной ветки %q", k, ref)
			}
		}
	}
	if tasks > 0 && g.BranchTemplate != "" {
		return fmt.Errorf("git.branch_template несовместим с git.branches с into")
	}
	if defaults > 1 || tasks > 1 && defaults == 0 {
		return fmt.Errorf("git.branches: выбери ровно один default для задач")
	}
	// Cutting releases from master and merging them back is valid. Check each graph independently.
	for _, field := range []string{"from", "merge_to"} {
		visiting, done := map[string]bool{}, map[string]bool{}
		var visit func(string) error
		visit = func(k string) error {
			if done[k] || k == "" {
				return nil
			}
			if visiting[k] {
				return fmt.Errorf("git.branches.%s: цикл %s", k, field)
			}
			visiting[k] = true
			b := g.Branches[k]
			next := b.MergeTo
			if field == "from" {
				next = []string{b.From}
			}
			for _, dst := range next {
				if err := visit(dst); err != nil {
					return err
				}
			}
			done[k] = true
			return nil
		}
		for k := range g.Branches {
			if err := visit(k); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g GitConfig) ActiveBranches(ctx context.Context, git GitRunner, root string) (map[string][]string, error) {
	remote := "refs/remotes/" + g.Normalized().Remote + "/"
	raw, err := git.Run(ctx, root, "for-each-ref", "--format=%(refname)", "refs/heads/", remote)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, ref := range strings.Fields(raw) {
		if ref == remote+"HEAD" {
			continue
		}
		names[strings.TrimPrefix(strings.TrimPrefix(ref, remote), "refs/heads/")] = true
	}
	out := map[string][]string{}
	for k, b := range g.Branches {
		out[k] = []string{}
		for name := range names {
			if b.Matches(k, name) {
				out[k] = append(out[k], name)
			}
		}
		slices.Sort(out[k])
	}
	return out, nil
}

// MergedBranches inspects active glob-patterned project branches (into == "") with merge_to
// and reports which targets each branch is already merged into.
func (g GitConfig) MergedBranches(ctx context.Context, git GitRunner, root string, active map[string][]string) (map[string]map[string][]string, error) {
	merged := map[string]map[string][]string{}
	if git == nil || root == "" {
		return merged, nil
	}
	remote := g.Normalized().Remote
	resolveSHA := func(branch string) (string, bool) {
		ref := ResolveTargetRef(ctx, git, root, branch, remote)
		sha, err := git.Run(ctx, root, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
		if err != nil || strings.TrimSpace(sha) == "" {
			return "", false
		}
		return strings.TrimSpace(sha), true
	}
	for k, b := range g.Branches {
		if b.Into != "" || len(b.MergeTo) == 0 || !strings.ContainsAny(b.Name(k), "*?") {
			continue
		}
		for _, br := range active[k] {
			brSHA, ok := resolveSHA(br)
			if !ok {
				continue
			}
			var targets []string
			for _, dstKey := range b.MergeTo {
				dstRole, exists := g.Branches[dstKey]
				if !exists {
					continue
				}
				dstName := dstRole.Name(dstKey)
				dstSHA, ok := resolveSHA(dstName)
				if !ok {
					continue
				}
				if brSHA != dstSHA {
					if _, err := git.Run(ctx, root, "merge-base", "--is-ancestor", "--end-of-options", brSHA, dstSHA); err == nil {
						targets = append(targets, dstName)
					}
					continue
				}
				if dstRole.Tags != "" && branchHasMatchingTag(ctx, git, root, brSHA, br, dstRole.Tags) {
					targets = append(targets, dstName)
				}
			}
			if len(targets) > 0 {
				if merged[k] == nil {
					merged[k] = map[string][]string{}
				}
				merged[k][br] = targets
			}
		}
	}
	return merged, nil
}

func branchHasMatchingTag(ctx context.Context, git GitRunner, root, sha, branch, tagPattern string) bool {
	out, err := git.Run(ctx, root, "tag", "--points-at", sha, "--list", "--", tagPattern)
	if err != nil || strings.TrimSpace(out) == "" {
		return false
	}
	lastSeg := branch
	if idx := strings.LastIndex(branch, "/"); idx >= 0 {
		lastSeg = branch[idx+1:]
	}
	wantNorm := strings.TrimPrefix(lastSeg, "v")
	for _, tag := range strings.Fields(out) {
		if tag == lastSeg || strings.TrimPrefix(tag, "v") == wantNorm {
			return true
		}
	}
	return false
}

func (g GitConfig) PushRule(branch string) string {
	rule := ""
	for k, b := range g.Branches {
		if b.Push != "" && b.Matches(k, branch) {
			if b.Push == "deny" {
				return "deny"
			}
			rule = b.Push
		}
	}
	return rule
}

// IsTargetPublicationDenied reports whether push rules forbid publishing PRs into target.
func (g GitConfig) IsTargetPublicationDenied(target string) bool {
	return g.PushRule(target) == "deny"
}

// IsFeaturePushDenied reports whether pushing feature branch (of workType) for target is forbidden.
func (g GitConfig) IsFeaturePushDenied(workType, branch, target string) bool {
	rule := g.PushRule(branch)
	return g.Branches[workType].Push == "deny" ||
		rule == "deny" ||
		(g.PushPolicy == "deny" && rule != "allow") ||
		g.Protected(branch) ||
		branch == target
}

func (g GitConfig) ForTask(key string) GitConfig {
	if b := g.Branches[key]; b.Into != "" {
		g.BranchTemplate = b.Name(key)
		if b.BranchPattern != "" {
			g.BranchPattern = b.BranchPattern
		}
	}
	return g
}

func (g GitConfig) branchExists(ctx context.Context, git GitRunner, root, branch string) (bool, error) {
	if git == nil || root == "" {
		return true, nil
	}
	remote := g.Normalized().Remote
	check := func() (bool, error) {
		out, err := git.Run(ctx, root, "for-each-ref", "--format=%(refname)", "refs/heads/"+branch, "refs/remotes/"+remote+"/"+branch)
		if err != nil {
			return false, err
		}
		return strings.TrimSpace(out) != "", nil
	}
	ok, err := check()
	if err != nil || ok || !g.FetchEnabled() {
		return ok, err
	}
	remotes, err := git.Run(ctx, root, "remote")
	if err != nil || !strings.Contains("\n"+remotes+"\n", "\n"+remote+"\n") {
		return false, err
	}
	if _, err := git.Run(ctx, root, "fetch", "--quiet", "--", remote); err != nil {
		return false, err
	}
	return check()
}

func (g GitConfig) ResolveTask(ctx context.Context, git GitRunner, root, key, target string) (string, string, error) {
	if key == "" {
		key = g.DefaultType()
	}
	var missingHint string
	if key != "" {
		b := g.Branches[key]
		if b.Into == "" {
			return "", "", fmt.Errorf("неизвестный --type %q", key)
		}
		dest := g.Branches[b.Into]
		if target == "" {
			target = dest.Name(b.Into)
			if strings.ContainsAny(target, "*?") {
				active, err := g.ActiveBranches(ctx, git, root)
				if err != nil {
					return "", "", err
				}
				found := active[b.Into]
				switch len(found) {
				case 0:
					from := g.DefaultBranch
					if dest.From != "" {
						from = g.Branches[dest.From].Name(dest.From)
					}
					return "", "", fmt.Errorf("нет веток %s: создай ветку от %s или выбери другой --type", target, from)
				case 1:
					target = found[0]
				default:
					return "", "", fmt.Errorf("найдено несколько веток: %s. Укажи --target <branch>", strings.Join(found, ", "))
				}
			} else if dest.From != "" {
				missingHint = g.Branches[dest.From].Name(dest.From)
			}
		} else if strings.ContainsAny(target, "*?") || !dest.Matches(b.Into, target) {
			return "", "", fmt.Errorf("целевая ветка %q не подходит для --type %s (ожидается %s)", target, key, dest.Name(b.Into))
		}
	}
	if target != "" && git != nil && root != "" {
		if _, err := git.Run(ctx, root, "check-ref-format", "refs/heads/"+target); err != nil || strings.HasPrefix(target, "-") {
			return "", "", fmt.Errorf("неверная целевая ветка %q", target)
		}
		exists, err := g.branchExists(ctx, git, root, target)
		if err != nil {
			return "", "", err
		}
		if !exists {
			if missingHint != "" {
				return "", "", fmt.Errorf("целевая ветка %q не найдена в Git (создай ветку от %s)", target, missingHint)
			}
			return "", "", fmt.Errorf("целевая ветка %q не найдена в Git", target)
		}
	}
	return key, target, nil
}

func (g GitConfig) GuardedBranches() []string {
	patterns := g.EffectiveProtectedBranches()
	for _, name := range []string{"main", "master"} {
		protect := true
		for k, b := range g.Branches {
			if b.Pattern(k) == name && !b.IsProtected() {
				protect = false
			}
		}
		if protect && !slices.Contains(patterns, name) {
			patterns = append(patterns, name)
		}
	}
	return patterns
}
