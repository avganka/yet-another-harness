package role

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

var (
	posIntRe = regexp.MustCompile(`^[1-9][0-9]*$`)
	shaHexRe = regexp.MustCompile(`^[a-f0-9]{7,64}$`)
)

// ReviewSpec builds the verified spec context block for Reviewer prompts.
func ReviewSpec(root, slug, expectedDigest string, includeBody bool) (string, error) {
	rel := fmt.Sprintf("docs/features/%s/spec.md", slug)
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		return "", err
	}
	if core.BytesDigest(data) != expectedDigest {
		return "", errors.New("Спека изменилась после согласования.")
	}
	text := string(data)
	criteria := core.CriterionLines(text)
	rows := make([]string, len(criteria))
	for i, n := range criteria {
		rows[i] = fmt.Sprintf("- spec.md:%d — ", n)
	}
	rowsText := strings.Join(rows, "\n")
	if !includeBody {
		return fmt.Sprintf(
			"\nЕдинственная спецификация для Spec — %s (согласованная ревизия не менялась, текст уже выше в чате). В разделе Spec заполни строки по каждому критерию:\n%s\n",
			rel, rowsText,
		), nil
	}
	return fmt.Sprintf(
		"\nЕдинственная спецификация для Spec — %s. Согласованный текст:\n%s\nКонец спецификации. В разделе Spec заполни строки по каждому критерию:\n%s\n",
		rel, text, rowsText,
	), nil
}

// Snapshot validates that spec/implementation artifacts and Git commits form a clean,
// reviewable snapshot for builder or reviewer (uniform across single-repo and multi-repo).
func Snapshot(ctx context.Context, git core.GitRunner, scope core.RepoScope, slug, roleName string, state *core.FlowState) (string, error) {
	if roleName == "planner" {
		return "", nil
	}
	root := scope.Root()
	folder := filepath.Join(root, "docs", "features", slug)
	specPath := filepath.Join(folder, "spec.md")
	implPath := filepath.Join(folder, "implementation.md")
	analysisPath := filepath.Join(folder, "analysis.md")

	rev, err := core.Field(specPath, "Ревизия")
	if err != nil {
		return "", err
	}
	specState, err := core.Field(specPath, "Состояние")
	if err != nil {
		return "", err
	}
	if !posIntRe.MatchString(rev) || specState != "согласована" {
		return "", errors.New("Сначала согласуй актуальную ревизию в чате Planner.")
	}

	if scope.IsWorkspace() {
		return workspaceSnapshot(ctx, git, root, slug, roleName, rev, specPath, implPath, analysisPath, state)
	}
	return singleRepoSnapshot(ctx, git, root, slug, roleName, rev, specPath, implPath, analysisPath, state)
}

func singleRepoSnapshot(ctx context.Context, git core.GitRunner, root, slug, roleName, rev, specPath, implPath, analysisPath string, state *core.FlowState) (string, error) {
	if roleName == "builder" {
		specData, err := os.ReadFile(specPath)
		if err != nil {
			return "", err
		}
		if len(core.CriterionLines(string(specData))) == 0 {
			return "", errors.New("В spec.md нужен список в разделе «Критерии приёмки».")
		}
		return fmt.Sprintf("Согласована ревизия %s.", rev), nil
	}

	implState, err := core.Field(implPath, "Состояние")
	if err != nil {
		return "", err
	}
	implRev, err := core.Field(implPath, "Ревизия spec.md")
	if err != nil {
		return "", err
	}
	if implState != "готова к ревью" || implRev != rev {
		return "", fmt.Errorf("Реализация ревизии %s ещё не готова к ревью.", rev)
	}
	base, err := core.Field(implPath, "Базовый SHA всей фичи")
	if err != nil {
		return "", err
	}
	end, err := core.Field(implPath, "Итоговый SHA кода")
	if err != nil {
		return "", err
	}
	analysisBase, err := core.Field(analysisPath, "Базовый SHA всей фичи")
	if err != nil {
		return "", err
	}
	if base != analysisBase {
		return "", errors.New("База реализации расходится с analysis.md.")
	}
	if state != nil && state.ReviewBase != "" {
		base = state.ReviewBase
	}
	if !shaHexRe.MatchString(base) || !shaHexRe.MatchString(end) {
		return "", errors.New("Проверь SHA в implementation.md.")
	}
	baseFull, err := git.Run(ctx, root, "rev-parse", "--verify", base+"^{commit}")
	if err != nil {
		return "", err
	}
	endFull, err := git.Run(ctx, root, "rev-parse", "--verify", end+"^{commit}")
	if err != nil {
		return "", err
	}
	if _, err := git.Run(ctx, root, "merge-base", "--is-ancestor", baseFull, endFull); err != nil {
		return "", err
	}
	if _, err := git.Run(ctx, root, "merge-base", "--is-ancestor", endFull, "HEAD"); err != nil {
		return "", err
	}

	committedPaths, statusPaths := buildSnapshotExcludeArgs(root, slug, "")
	diffArgs := append([]string{"diff", "--name-only", endFull, "HEAD"}, committedPaths...)
	afterDiff, err := git.Run(ctx, root, diffArgs...)
	if err != nil {
		return "", err
	}
	stArgs := append([]string{"status", "--porcelain", "--untracked-files=all"}, statusPaths...)
	dirty, err := git.Run(ctx, root, stArgs...)
	if err != nil {
		return "", err
	}
	if afterDiff != "" || dirty != "" {
		return "", errors.New("Вне артефактов есть изменения после итогового SHA. Обнови реализацию перед ревью.")
	}
	note := fmt.Sprintf("Ревизия %s. Пользователь передал на ревью диапазон %s..%s.", rev, baseFull, endFull)
	if state != nil && state.ReviewBase != "" {
		note += " После синхронизации укажи в review.md Базовый SHA всей фичи — " + state.ReviewBase + "."
	}
	return note, nil
}

func workspaceSnapshot(ctx context.Context, git core.GitRunner, root, slug, roleName, rev, specPath, implPath, analysisPath string, state *core.FlowState) (string, error) {
	cfg, err := workspace.LoadConfig(ctx, git, root)
	if err != nil {
		return "", err
	}
	rawAffected, err := core.Field(specPath, "Затронутые репозитории")
	if err != nil {
		return "", err
	}
	affected, err := workspace.ParseAffectedRepos(rawAffected, &cfg)
	if err != nil {
		return "", err
	}
	if roleName == "builder" {
		specData, err := os.ReadFile(specPath)
		if err != nil {
			return "", err
		}
		if len(core.CriterionLines(string(specData))) == 0 {
			return "", errors.New("В spec.md нужен список в разделе «Критерии приёмки».")
		}
		return fmt.Sprintf("Согласована ревизия %s. Затронутые репозитории: %s.", rev, strings.Join(affected, ", ")), nil
	}

	implState, err := core.Field(implPath, "Состояние")
	if err != nil {
		return "", err
	}
	implRev, err := core.Field(implPath, "Ревизия spec.md")
	if err != nil {
		return "", err
	}
	if implState != "готова к ревью" || implRev != rev {
		return "", fmt.Errorf("Реализация ревизии %s ещё не готова к ревью.", rev)
	}
	baseRoot, err := core.Field(implPath, "Базовый SHA всей фичи")
	if err != nil {
		return "", err
	}
	analysisBase, err := core.Field(analysisPath, "Базовый SHA всей фичи")
	if err != nil {
		return "", err
	}
	if baseRoot != analysisBase {
		return "", errors.New("База реализации расходится с analysis.md.")
	}
	if !shaHexRe.MatchString(baseRoot) {
		return "", errors.New("Проверь базовый SHA в implementation.md.")
	}
	baseRootFull, err := git.Run(ctx, root, "rev-parse", "--verify", baseRoot+"^{commit}")
	if err != nil {
		return "", err
	}
	if _, err := git.Run(ctx, root, "merge-base", "--is-ancestor", baseRootFull, "HEAD"); err != nil {
		return "", err
	}

	var reposState map[string]core.RepoState
	if state != nil {
		reposState = state.Repos
	}
	if !sameStringSet(keysOfRepoState(reposState), affected) {
		return "", errors.New("Список репозиториев в состоянии фичи не совпадает с spec.md. Запусти FLOW build заново.")
	}
	rawEndsStr, err := core.Field(implPath, "Итоговый SHA кода")
	if err != nil {
		return "", err
	}
	rawEnds, err := workspace.ParseRepoSHAs(rawEndsStr)
	if err != nil {
		return "", err
	}
	if !sameStringSet(keysOfStringMap(rawEnds), affected) {
		sortedAff := append([]string(nil), affected...)
		sort.Strings(sortedAff)
		return "", fmt.Errorf("В «Итоговый SHA кода» должны быть указаны ровно затронутые репозитории: %s.", strings.Join(sortedAff, ", "))
	}

	sortedAff := append([]string(nil), affected...)
	sort.Strings(sortedAff)
	var ranges []string
	wsEndSHA := ""
	for _, name := range sortedAff {
		wt := workspace.RepoWorktreePath(root, cfg, name)
		info, statErr := os.Stat(wt)
		if statErr != nil || !info.IsDir() {
			return "", fmt.Errorf("Не найден worktree репозитория «%s»: %s", name, wt)
		}
		expectedBranch := reposState[name].Branch
		curBranch, err := git.Run(ctx, wt, "branch", "--show-current")
		if err != nil {
			return "", err
		}
		if curBranch != expectedBranch {
			label := curBranch
			if label == "" {
				label = "HEAD"
			}
			return "", fmt.Errorf("Репозиторий «%s» на ветке «%s», ожидалась «%s».", name, label, expectedBranch)
		}
		baseSHA, err := git.Run(ctx, wt, "rev-parse", "--verify", reposState[name].Base+"^{commit}")
		if err != nil {
			return "", err
		}
		endSHA, err := git.Run(ctx, wt, "rev-parse", "--verify", rawEnds[name]+"^{commit}")
		if err != nil {
			return "", err
		}
		if _, err := git.Run(ctx, wt, "merge-base", "--is-ancestor", baseSHA, endSHA); err != nil {
			return "", err
		}
		if _, err := git.Run(ctx, wt, "merge-base", "--is-ancestor", endSHA, "HEAD"); err != nil {
			return "", err
		}
		if name == workspace.WorkspaceRepoName {
			wsEndSHA = endSHA
		} else {
			afterDiff, err := git.Run(ctx, wt, "diff", "--name-only", endSHA, "HEAD")
			if err != nil {
				return "", err
			}
			dirty, err := git.Run(ctx, wt, "status", "--porcelain", "--untracked-files=all")
			if err != nil {
				return "", err
			}
			if afterDiff != "" || dirty != "" {
				return "", fmt.Errorf("В репозитории «%s» есть изменения после итогового SHA или незакоммиченные файлы.", name)
			}
		}
		ranges = append(ranges, fmt.Sprintf("%s (%s..%s)", name, baseSHA, endSHA))
	}

	committedPaths, statusPaths := buildSnapshotExcludeArgs(root, slug, cfg.ReposDir)
	rootCompare := baseRootFull
	if wsEndSHA != "" {
		rootCompare = wsEndSHA
	}
	diffArgs := append([]string{"diff", "--name-only", rootCompare, "HEAD"}, committedPaths...)
	afterDiff, err := git.Run(ctx, root, diffArgs...)
	if err != nil {
		return "", err
	}
	stArgs := append([]string{"status", "--porcelain", "--untracked-files=all"}, statusPaths...)
	dirty, err := git.Run(ctx, root, stArgs...)
	if err != nil {
		return "", err
	}
	if afterDiff != "" || dirty != "" {
		return "", errors.New("В корне workspace есть посторонние изменения вне артефактов фичи.")
	}
	return fmt.Sprintf("Ревизия %s. Пользователь передал на ревью диапазоны: %s.", rev, strings.Join(ranges, ", ")), nil
}

func buildSnapshotExcludeArgs(root, slug, reposDir string) (committed []string, status []string) {
	base := []string{"--", "."}
	if reposDir != "" {
		base = append(base, ":(exclude)"+reposDir)
	}
	for _, name := range []string{"analysis", "spec", "implementation", "review", "summary"} {
		base = append(base, fmt.Sprintf(":(exclude)docs/features/%s/%s.md", slug, name))
	}
	committed = append([]string(nil), base...)
	status = append([]string(nil), base...)

	manifestPath := filepath.Join(root, "docs", "agent-workflow", "installed-files.txt")
	if data, err := os.ReadFile(manifestPath); err == nil {
		status = append(status, ":(exclude)docs/agent-workflow/installed-files.txt")
		for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			parts := strings.SplitN(strings.TrimSpace(line), " ", 2)
			if len(parts) != 2 {
				continue
			}
			checksum, rel := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			if (!strings.HasPrefix(rel, "docs/agent-workflow/") && !strings.HasPrefix(rel, ".agents/skills/")) || strings.Contains(rel, "..") {
				continue
			}
			full := filepath.Join(root, rel)
			linfo, lerr := os.Lstat(full)
			if lerr != nil || linfo.IsDir() || linfo.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if dig, ok, _ := core.FileDigest(full); ok && dig == checksum {
				status = append(status, ":(exclude,literal)"+rel)
			}
		}
	}
	return committed, status
}

func keysOfRepoState(m map[string]core.RepoState) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func keysOfStringMap(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, s := range a {
		set[s] = true
	}
	for _, s := range b {
		if !set[s] {
			return false
		}
	}
	return true
}
