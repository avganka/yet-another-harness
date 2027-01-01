package finish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"yah/internal/core"
	"yah/internal/workspace"
	"yah/internal/worktree"
)

func checkClean(ctx context.Context, git core.GitRunner, root string, extraArgs ...string) error {
	args := append([]string{"status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none", "--", "."}, extraArgs...)
	status, err := git.Run(ctx, root, args...)
	if err != nil {
		return err
	}
	if status != "" {
		return fmt.Errorf("Есть несохранённые изменения в %s:\n%s", root, status)
	}
	gitDir, err := git.Run(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	for _, marker := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer"} {
		if _, err := os.Stat(filepath.Join(gitDir, marker)); err == nil {
			return fmt.Errorf("В %s не завершена операция Git (%s).", root, marker)
		}
	}
	return nil
}

func isAncestor(ctx context.Context, git core.GitRunner, root, older, newer string) (bool, error) {
	_, stderr, code, _ := git.RunWithEnv(ctx, root, nil, "", "merge-base", "--is-ancestor", "--end-of-options", older, newer)
	if code == 0 {
		return true, nil
	}
	if code == 1 {
		return false, nil
	}
	detail := strings.TrimSpace(stderr)
	if detail == "" {
		detail = "Не удалось сравнить коммиты."
	}
	return false, errors.New(detail)
}

func mergedTree(ctx context.Context, git core.GitRunner, root, target, source, label string) (string, error) {
	stdout, stderr, code, _ := git.RunWithEnv(ctx, root, nil, "", "merge-tree", "--write-tree", "--no-messages", "--name-only", target, source)
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(stdout, "\r\n", "\n"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	if code == 1 && len(lines) > 0 {
		prefix := ""
		if label != "" {
			prefix = fmt.Sprintf("[%s] ", label)
		}
		return "", fmt.Errorf(
			"%sСлияние с основной веткой даст конфликт в файлах: %s. Синхронизируй ветку фичи через FLOW sync.",
			prefix, strings.Join(lines[1:], ", "),
		)
	}
	if code != 0 || len(lines) != 1 {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = "git merge-tree --write-tree недоступен. Нужен Git 2.38 или новее."
		}
		return "", errors.New(detail)
	}
	return lines[0], nil
}

// Fingerprint computes a deterministic SHA-256 fingerprint of a finish plan map.
// Go's encoding/json marshals map keys in sorted order, matching Python's sort_keys=True.
func Fingerprint(plan map[string]any) (string, error) {
	data, err := json.Marshal(plan)
	if err != nil {
		return "", err
	}
	return core.BytesDigest(data), nil
}

// PlanOptions configures finish plan and merge behavior.
type PlanOptions struct {
	DraftOnly        bool
	DisableAutoMerge bool
}

// Plan builds a dry-run merge plan for an accepted single-repo or multi-repo feature.
// In multi-repo workspaces, git merge-tree checks run in parallel across repositories.
func Plan(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState) (map[string]any, error) {
	return PlanWithOptions(ctx, hctx, slug, state, PlanOptions{})
}

// PlanWithOptions builds a dry-run merge plan with explicit options (e.g. DraftOnly, DisableAutoMerge).
func PlanWithOptions(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState, opts PlanOptions) (map[string]any, error) {
	if state == nil || state.Stage != "accepted" {
		return nil, errors.New("Сначала дождись приёмки Reviewer.")
	}
	var plan map[string]any
	var err error
	if hctx.Scope.IsWorkspace() {
		plan, err = planWorkspace(ctx, hctx, slug, state)
	} else {
		plan, err = planSingle(ctx, hctx, slug, state)
	}
	if err != nil {
		return nil, err
	}
	if err = configurePlan(ctx, hctx, slug, state, plan, opts); err != nil {
		return nil, err
	}
	return plan, nil
}

// A closed branch is merged by object ID without touching any checkout.
func targetCheckout(ctx context.Context, git core.GitRunner, root, branch string) (string, error) {
	raw, err := git.RunRaw(ctx, root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", err
	}
	var path string
	for _, field := range strings.Split(raw, "\x00") {
		if strings.HasPrefix(field, "worktree ") {
			path = strings.TrimPrefix(field, "worktree ")
		}
		if field == "branch refs/heads/"+branch {
			current, err := git.Run(ctx, path, "symbolic-ref", "HEAD")
			if err != nil {
				return "", err
			}
			if current != "refs/heads/"+branch {
				return "", fmt.Errorf("ветка %s изменилась", branch)
			}
			return path, checkClean(ctx, git, path)
		}
	}
	return "", nil
}

func planSingle(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState) (map[string]any, error) {
	root := resolveClean(hctx.Root)
	git := hctx.Git
	branch, err := git.Run(ctx, root, "branch", "--show-current")
	if err != nil {
		return nil, err
	}
	mainPath, err := workspace.MainCheckout(ctx, git, root)
	if err != nil {
		return nil, err
	}
	targetBranch := state.Target(hctx.Scope.DefaultBranch())
	finishMode := hctx.Config.EffectiveGit().FinishMode
	if branch == "" || branch == targetBranch || hctx.Config.EffectiveGit().Protected(branch) || mainPath == root {
		return nil, errors.New("Завершение доступно только из отдельного worktree фичи.")
	}
	if finishMode == "local-merge" {
		if _, err := targetCheckout(ctx, git, mainPath, targetBranch); err != nil {
			return nil, err
		}
	}
	rootCommon, err := core.GitCommonDir(ctx, git, root)
	if err != nil {
		return nil, err
	}
	mainCommon, err := core.GitCommonDir(ctx, git, mainPath)
	if err != nil {
		return nil, err
	}
	if rootCommon != mainCommon {
		return nil, errors.New("Основной checkout принадлежит другому репозиторию.")
	}

	files, err := verifyAcceptedArtifacts(root, slug, state, SummaryOptional(hctx))
	if err != nil {
		return nil, err
	}
	folderRel := filepath.ToSlash(filepath.Join("docs", "features", slug))
	baseField, err := core.Field(filepath.Join(root, folderRel, "implementation.md"), "Базовый SHA всей фичи")
	if err != nil {
		return nil, err
	}
	analysisBase, err := core.Field(filepath.Join(root, folderRel, "analysis.md"), "Базовый SHA всей фичи")
	if err != nil {
		return nil, err
	}
	if baseField != analysisBase {
		return nil, errors.New("База фичи изменилась.")
	}

	source, err := git.Run(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	targetSHA, targetLocalSHA, err := planTarget(ctx, hctx, mainPath, targetBranch, hctx.Config.EffectiveGit(), true)
	if err != nil {
		return nil, err
	}
	endFull, err := git.Run(ctx, root, "rev-parse", "--verify", "--end-of-options", state.End+"^{commit}")
	if err != nil {
		return nil, err
	}
	baseFull, err := git.Run(ctx, root, "rev-parse", "--verify", "--end-of-options", baseField+"^{commit}")
	if err != nil {
		return nil, err
	}
	ancBaseTarget, err := isAncestor(ctx, git, root, baseFull, targetSHA)
	if err != nil {
		return nil, err
	}
	if !ancBaseTarget {
		return nil, errors.New("Основная ветка не содержит проверенную базу фичи (история переписана). Слияние через FLOW невозможно.")
	}
	ancBaseEnd, err := isAncestor(ctx, git, root, baseFull, endFull)
	if err != nil {
		return nil, err
	}
	ancEndSource, err := isAncestor(ctx, git, root, endFull, source)
	if err != nil {
		return nil, err
	}
	if !ancBaseEnd || !ancEndSource {
		return nil, errors.New("Ветка фичи не продолжает проверенный снимок.")
	}

	exclusions := excludeLiteralArgs(files)
	if err := checkClean(ctx, git, root, exclusions...); err != nil {
		return nil, err
	}
	diffArgs := append([]string{"diff", "--name-only", endFull, source, "--", "."}, exclusions...)
	afterReview, err := git.Run(ctx, root, diffArgs...)
	if err != nil {
		return nil, err
	}
	if afterReview != "" {
		return nil, errors.New("Код изменился после ревью.")
	}
	mainTouched, err := git.Run(ctx, root, "diff", "--name-only", baseFull, targetSHA, "--", folderRel)
	if err != nil {
		return nil, err
	}
	if mainTouched != "" {
		return nil, fmt.Errorf("Основная ветка изменила %s после старта фичи.", folderRel)
	}

	tree, err := mergedTree(ctx, git, root, targetSHA, source, "")
	if err != nil {
		return nil, err
	}
	mainCommits, _ := git.Run(ctx, root, "log", "--oneline", "--no-decorate", baseFull+".."+targetSHA)
	changes, _ := git.Run(ctx, root, "diff", "--stat", targetSHA+"..."+source)

	res := map[string]any{
		"branch": branch, "default_branch": targetBranch, "target_branch": targetBranch,
		"worktree":     root,
		"main_path":    mainPath,
		"main":         targetSHA,
		"base":         baseFull,
		"source":       source,
		"end":          endFull,
		"files":        files,
		"tree":         tree,
		"main_commits": mainCommits,
		"changes":      changes,
	}
	if targetLocalSHA != targetSHA {
		res["main_local"] = targetLocalSHA
	}
	return res, nil
}

func planWorkspace(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState) (map[string]any, error) {
	root := resolveClean(hctx.Root)
	git := hctx.Git
	cfg, err := workspace.LoadConfig(ctx, git, root)
	if err != nil {
		return nil, err
	}
	targetBranch := state.Target(cfg.DefaultBranch)
	branch, err := git.Run(ctx, root, "branch", "--show-current")
	if err != nil {
		return nil, err
	}
	mainPath, err := workspace.MainCheckout(ctx, git, root)
	if err != nil {
		return nil, err
	}
	finishMode := hctx.Config.EffectiveGit().FinishMode
	if branch == "" || hctx.Config.EffectiveGit().Protected(branch) || branch == targetBranch || mainPath == root {
		return nil, errors.New("Завершение доступно только из отдельного worktree фичи.")
	}
	if finishMode == "local-merge" {
		if _, err := targetCheckout(ctx, git, mainPath, targetBranch); err != nil {
			return nil, err
		}
	}
	rootCommon, err := core.GitCommonDir(ctx, git, root)
	if err != nil {
		return nil, err
	}
	mainCommon, err := core.GitCommonDir(ctx, git, mainPath)
	if err != nil {
		return nil, err
	}
	if rootCommon != mainCommon {
		return nil, errors.New("Основной checkout принадлежит другому репозиторию.")
	}

	files, err := verifyAcceptedArtifacts(root, slug, state, SummaryOptional(hctx))
	if err != nil {
		return nil, err
	}
	folderRel := filepath.ToSlash(filepath.Join("docs", "features", slug))
	baseField, err := core.Field(filepath.Join(root, folderRel, "implementation.md"), "Базовый SHA всей фичи")
	if err != nil {
		return nil, err
	}
	analysisBase, err := core.Field(filepath.Join(root, folderRel, "analysis.md"), "Базовый SHA всей фичи")
	if err != nil {
		return nil, err
	}
	if baseField != analysisBase {
		return nil, errors.New("База фичи изменилась.")
	}

	source, err := git.Run(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	_, rootAffected := state.Repos[workspace.WorkspaceRepoName]
	targetSHA, targetLocalSHA, err := planTarget(ctx, hctx, mainPath, targetBranch, hctx.Config.EffectiveGit(), rootAffected)
	if err != nil {
		return nil, err
	}
	baseFull, err := git.Run(ctx, root, "rev-parse", "--verify", "--end-of-options", baseField+"^{commit}")
	if err != nil {
		return nil, err
	}
	if anc, err := isAncestor(ctx, git, root, baseFull, targetSHA); err != nil || !anc {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s workspace не содержит проверенную базу фичи (история переписана).", targetBranch)
	}
	if anc, err := isAncestor(ctx, git, root, baseFull, source); err != nil || !anc {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("Ветка workspace не продолжает проверенную базу.")
	}
	exclusions := excludeLiteralArgs(files)
	if err := checkClean(ctx, git, root, exclusions...); err != nil {
		return nil, err
	}
	if len(state.Repos) == 0 || len(state.Repos) != len(state.ReposEnd) {
		return nil, errors.New("В состоянии multi-repo фичи отсутствуют проверенные SHA репозиториев.")
	}
	for k := range state.Repos {
		if _, ok := state.ReposEnd[k]; !ok {
			return nil, errors.New("В состоянии multi-repo фичи отсутствуют проверенные SHA репозиториев.")
		}
	}

	if _, hasRoot := state.Repos[workspace.WorkspaceRepoName]; hasRoot {
		wsEnd, err := git.Run(ctx, root, "rev-parse", "--verify", "--end-of-options", state.ReposEnd[workspace.WorkspaceRepoName]+"^{commit}")
		if err != nil {
			return nil, err
		}
		anc1, _ := isAncestor(ctx, git, root, baseFull, wsEnd)
		anc2, _ := isAncestor(ctx, git, root, wsEnd, source)
		if !anc1 || !anc2 {
			return nil, errors.New("Ветка workspace не продолжает проверенный снимок.")
		}
		diffArgs := append([]string{"diff", "--name-only", wsEnd, source, "--", "."}, exclusions...)
		if after, err := git.Run(ctx, root, diffArgs...); err != nil || after != "" {
			if err != nil {
				return nil, err
			}
			return nil, errors.New("В корне workspace код изменился после ревью.")
		}
	} else {
		diffArgs := append([]string{"diff", "--name-only", baseFull, source, "--", "."}, exclusions...)
		if after, err := git.Run(ctx, root, diffArgs...); err != nil || after != "" {
			if err != nil {
				return nil, err
			}
			return nil, errors.New("В корне workspace есть посторонние коммиты вне артефактов фичи.")
		}
	}
	if touched, err := git.Run(ctx, root, "diff", "--name-only", baseFull, targetSHA, "--", folderRel); err != nil || touched != "" {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s workspace изменила %s после старта фичи.", targetBranch, folderRel)
	}

	// Run merge-tree & per-repo verification in parallel across workspace root and all affected child repos.
	var childNames []string
	for name := range state.Repos {
		if name != workspace.WorkspaceRepoName {
			childNames = append(childNames, name)
		}
	}
	sort.Strings(childNames)

	var (
		rootTree   string
		rootErr    error
		childPlans = make([]map[string]any, len(childNames))
		childErrs  = make([]error, len(childNames))
		childConfl = make([]string, len(childNames))
		rootConfl  string
		wg         sync.WaitGroup
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		t, err := mergedTree(ctx, git, root, targetSHA, source, "workspace")
		if err != nil {
			if strings.Contains(err.Error(), "конфликт") {
				rootConfl = err.Error()
			} else {
				rootErr = err
			}
			return
		}
		rootTree = t
	}()

	for i, name := range childNames {
		wg.Add(1)
		go func(idx int, repoName string) {
			defer wg.Done()
			rs := state.Repos[repoName]
			info := cfg.Repos[repoName]
			repoMain := info.MainPath
			repoWT := workspace.RepoWorktreePath(root, cfg, repoName)
			repoDefault := rs.Target()
			if repoDefault == "" {
				repoDefault = info.DefaultBranch
			}

			if finishMode == "local-merge" {
				if _, err := targetCheckout(ctx, git, repoMain, repoDefault); err != nil {
					childErrs[idx] = err
					return
				}
			}
			wb, err := git.Run(ctx, repoWT, "branch", "--show-current")
			if err != nil {
				childErrs[idx] = err
				return
			}
			if wb != rs.Branch || wb == repoDefault {
				childErrs[idx] = fmt.Errorf("Worktree «%s» не на ветке %s.", repoName, rs.Branch)
				return
			}
			if err := checkClean(ctx, git, repoWT); err != nil {
				childErrs[idx] = err
				return
			}
			rSource, err := git.Run(ctx, repoWT, "rev-parse", "HEAD")
			if err != nil {
				childErrs[idx] = err
				return
			}
			local, err := core.LoadGateConfig(repoMain)
			if err != nil {
				childErrs[idx] = err
				return
			}
			rTarget, rTargetLocal, err := planTarget(ctx, hctx, repoMain, repoDefault, core.MergeGitConfig(hctx.Config.Git, local.Git), true)
			if err != nil {
				childErrs[idx] = err
				return
			}
			rBase, err := git.Run(ctx, repoWT, "rev-parse", "--verify", "--end-of-options", rs.Base+"^{commit}")
			if err != nil {
				childErrs[idx] = err
				return
			}
			rEnd, err := git.Run(ctx, repoWT, "rev-parse", "--verify", "--end-of-options", state.ReposEnd[repoName]+"^{commit}")
			if err != nil {
				childErrs[idx] = err
				return
			}
			if anc, err := isAncestor(ctx, git, repoWT, rBase, rTarget); err != nil || !anc {
				if err != nil {
					childErrs[idx] = err
				} else {
					childErrs[idx] = fmt.Errorf("[%s] Ветка %s не содержит проверенную базу фичи (история переписана).", repoName, repoDefault)
				}
				return
			}
			if anc, err := isAncestor(ctx, git, repoWT, rBase, rEnd); err != nil || !anc || rEnd != rSource {
				if err != nil {
					childErrs[idx] = err
				} else {
					childErrs[idx] = fmt.Errorf("[%s] Код изменился после ревью.", repoName)
				}
				return
			}
			rTree, err := mergedTree(ctx, git, repoWT, rTarget, rSource, repoName)
			if err != nil {
				if strings.Contains(err.Error(), "конфликт") {
					childConfl[idx] = err.Error()
				} else {
					childErrs[idx] = err
				}
				return
			}
			alreadyMerged, _ := isAncestor(ctx, git, repoWT, rSource, rTarget)
			mc, _ := git.Run(ctx, repoWT, "log", "--oneline", "--no-decorate", rBase+".."+rTarget)
			ch, _ := git.Run(ctx, repoWT, "diff", "--stat", rTarget+"..."+rSource)
			planEntry := map[string]any{
				"branch":         rs.Branch,
				"default_branch": repoDefault,
				"worktree":       repoWT,
				"main_path":      repoMain,
				"main":           rTarget,
				"base":           rBase,
				"source":         rSource,
				"end":            rEnd,
				"tree":           rTree,
				"has_changes":    !alreadyMerged,
				"main_commits":   mc,
				"changes":        ch,
			}
			if rTargetLocal != rTarget {
				planEntry["main_local"] = rTargetLocal
			}
			childPlans[idx] = planEntry
		}(i, name)
	}
	wg.Wait()

	if rootErr != nil {
		return nil, rootErr
	}
	for _, err := range childErrs {
		if err != nil {
			return nil, err
		}
	}
	var conflicts []string
	if rootConfl != "" {
		conflicts = append(conflicts, rootConfl)
	}
	for _, c := range childConfl {
		if c != "" {
			conflicts = append(conflicts, c)
		}
	}
	if len(conflicts) > 0 {
		return nil, errors.New(strings.Join(conflicts, "\n"))
	}

	reposPlan := map[string]any{}
	for i, name := range childNames {
		reposPlan[name] = childPlans[i]
	}
	mainCommits, _ := git.Run(ctx, root, "log", "--oneline", "--no-decorate", baseFull+".."+targetSHA)
	changes, _ := git.Run(ctx, root, "diff", "--stat", targetSHA+"..."+source)

	wsPlan := map[string]any{
		"workspace":      true,
		"branch":         branch,
		"default_branch": targetBranch,
		"target_branch":  targetBranch,
		"worktree":       root,
		"main_path":      mainPath,
		"main":           targetSHA,
		"base":           baseFull,
		"source":         source,
		"end":            state.End,
		"files":          files,
		"tree":           rootTree,
		"main_commits":   mainCommits,
		"changes":        changes,
		"repos":          reposPlan,
	}
	if targetLocalSHA != targetSHA {
		wsPlan["main_local"] = targetLocalSHA
	}
	return wsPlan, nil
}

// EffectiveCommitArtifacts reports whether feature artifacts should be committed
// for the given context (single-repo or multi-repo workspace).
func EffectiveCommitArtifacts(hctx *core.Context) bool {
	if hctx == nil {
		return true
	}
	g := hctx.Config.EffectiveGit()
	isWS := hctx.Scope != nil && hctx.Scope.IsWorkspace()
	return g.ShouldCommitArtifacts(g.FinishMode) || (isWS && g.CommitArtifacts == "local-only")
}

// SummaryOptional reports whether docs/features/<slug>/summary.md is optional
// (only when finish_mode == "local-merge" and EffectiveCommitArtifacts is false).
func SummaryOptional(hctx *core.Context) bool {
	if hctx == nil {
		return false
	}
	return hctx.Config.EffectiveGit().FinishMode == "local-merge" && !EffectiveCommitArtifacts(hctx)
}

func verifyAcceptedArtifacts(root, slug string, state *core.FlowState, summaryOptional bool) (map[string]string, error) {
	folderRel := filepath.ToSlash(filepath.Join("docs", "features", slug))
	files := make(map[string]string, 5)
	for _, name := range []string{"analysis", "spec", "implementation", "review", "summary"} {
		rel := folderRel + "/" + name + ".md"
		full := filepath.Join(root, rel)
		info, err := os.Lstat(full)
		if name == "summary" && summaryOptional && os.IsNotExist(err) {
			continue
		}
		if err != nil || info.IsDir() || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("Проверь %s.", rel)
		}
		data, err := os.ReadFile(full)
		if err != nil || len(strings.TrimSpace(string(data))) == 0 {
			return nil, fmt.Errorf("Проверь %s.", rel)
		}
		dig := core.BytesDigest(data)
		files[rel] = dig
		switch name {
		case "spec":
			if dig != state.Spec {
				return nil, fmt.Errorf("%s изменён после приёмки.", rel)
			}
		case "implementation":
			if dig != state.Implementation {
				return nil, fmt.Errorf("%s изменён после приёмки.", rel)
			}
		case "review":
			if dig != state.Report {
				return nil, fmt.Errorf("%s изменён после приёмки.", rel)
			}
		}
	}
	verdict, err := core.Field(filepath.Join(root, folderRel, "review.md"), "Вердикт")
	if err != nil || verdict != "принято" {
		return nil, errors.New("Нет приёмки.")
	}
	return files, nil
}

func excludeLiteralArgs(files map[string]string) []string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = ":(exclude,literal)" + k
	}
	return out
}

func mergeSingleRepo(ctx context.Context, git core.GitRunner, repoMain, message, source, expectedTree, targetBranch, strategy, expectedTargetSHA, expectedLocalSHA string) (string, error) {
	checkout, err := targetCheckout(ctx, git, repoMain, targetBranch)
	if err != nil {
		return "", err
	}
	if checkout == "" {
		ref := "refs/heads/" + targetBranch
		oldRef := expectedLocalSHA
		if cur, err := git.Run(ctx, repoMain, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}"); err != nil {
			if expectedLocalSHA != "" {
				return "", errors.New("Целевая ветка изменилась после подтверждения.")
			}
			oldRef = ""
		} else if cur != expectedLocalSHA {
			return "", errors.New("Целевая ветка изменилась после подтверждения.")
		} else {
			oldRef = cur
		}

		next := source
		switch strategy {
		case "ff-only":
			if merged, err := isAncestor(ctx, git, repoMain, source, expectedTargetSHA); err != nil {
				return "", err
			} else if merged {
				next = expectedTargetSHA
			}
		case "no-ff":
			if merged, err := isAncestor(ctx, git, repoMain, source, expectedTargetSHA); err != nil {
				return "", err
			} else if merged {
				next = expectedTargetSHA
			} else {
				next, err = git.Run(ctx, repoMain, "commit-tree", expectedTree, "-p", expectedTargetSHA, "-p", source, "-m", message)
				if err != nil {
					return "", err
				}
			}
		case "squash":
			targetTree, err := git.Run(ctx, repoMain, "rev-parse", "--verify", "--end-of-options", expectedTargetSHA+"^{tree}")
			if err == nil && expectedTree == targetTree {
				next = expectedTargetSHA
			} else {
				next, err = git.Run(ctx, repoMain, "commit-tree", expectedTree, "-p", expectedTargetSHA, "-m", message)
				if err != nil {
					return "", err
				}
			}
		default:
			next, err = git.Run(ctx, repoMain, "commit-tree", expectedTree, "-p", expectedTargetSHA, "-m", message)
			if err != nil {
				return "", err
			}
		}
		if oldRef != "" && next == oldRef {
			return next, nil
		}
		_, err = git.Run(ctx, repoMain, "update-ref", ref, next, oldRef)
		return next, err
	}
	repoMain = checkout
	preMergeHead, err := git.Run(ctx, repoMain, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if preMergeHead != expectedTargetSHA {
		return "", errors.New("Целевая ветка изменилась после подтверждения.")
	}
	args := []string{"merge", "--no-overwrite-ignore", "--" + strategy}
	if strategy == "no-ff" {
		args = append(args, "-m", message)
	}
	if _, err := git.Run(ctx, repoMain, append(args, source)...); err != nil {
		if gd, gerr := git.Run(ctx, repoMain, "rev-parse", "--absolute-git-dir"); gerr == nil {
			if _, serr := os.Stat(filepath.Join(gd, "MERGE_HEAD")); serr == nil {
				_, _ = git.Run(ctx, repoMain, "merge", "--abort")
			}
		}
		return "", err
	}
	if strategy == "squash" {
		if staged, err := git.Run(ctx, repoMain, "diff", "--cached", "--name-only"); err != nil {
			return "", err
		} else if staged != "" {
			_, stderr, _, err := git.RunWithEnv(ctx, repoMain, []string{"YAH_ALLOW_MAIN_COMMIT=1"}, "", "commit", "-m", message)
			if err != nil {
				_, _ = git.Run(ctx, repoMain, "reset", "--merge", preMergeHead)
				return "", fmt.Errorf("squash: %w %s", err, stderr)
			}
		}
	}
	res, err := git.Run(ctx, repoMain, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	actualTree, err := git.Run(ctx, repoMain, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return "", err
	}
	if actualTree != expectedTree {
		_, _ = git.Run(ctx, repoMain, "reset", "--hard", preMergeHead)
		return "", fmt.Errorf("Итоговое дерево %s отличается от предпросмотра слияния. Слияние откачено, worktree сохранён.", targetBranch)
	}
	if err := checkClean(ctx, git, repoMain); err != nil {
		return "", err
	}
	return res, nil
}

func syncWorkspaceAfterMerge(ctx context.Context, git core.GitRunner, mainPath, slug string) (string, bool, error) {
	if _, err := workspace.SyncWorkspace(ctx, git, mainPath); err != nil {
		return "", false, err
	}
	var syncPaths []string
	for _, p := range []string{workspace.ServicesDoc, ".agents/skills"} {
		if _, err := os.Stat(filepath.Join(mainPath, p)); err == nil {
			syncPaths = append(syncPaths, p)
			continue
		}
		if tracked, _ := git.Run(ctx, mainPath, "ls-files", "--", p); tracked != "" {
			syncPaths = append(syncPaths, p)
		}
	}
	if len(syncPaths) == 0 {
		return "", false, nil
	}
	stArgs := append([]string{"status", "--porcelain", "--untracked-files=all", "--"}, syncPaths...)
	dirty, err := git.Run(ctx, mainPath, stArgs...)
	if err != nil || dirty == "" {
		return "", false, err
	}
	addArgs := append([]string{"add", "-A", "--"}, syncPaths...)
	if _, err := git.Run(ctx, mainPath, addArgs...); err != nil {
		return "", false, err
	}
	commitArgs := append([]string{"commit", "-m", fmt.Sprintf("Sync workspace services after %s", slug), "--"}, syncPaths...)
	stdout, stderr, code, err := git.RunWithEnv(ctx, mainPath, []string{"YAH_ALLOW_MAIN_COMMIT=1"}, "", commitArgs...)
	if err != nil || code != 0 {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = strings.TrimSpace(stdout)
		}
		if detail == "" {
			detail = "Не удалось закоммитить синхронизацию workspace."
		}
		return "", false, errors.New(detail)
	}
	if err := checkClean(ctx, git, mainPath); err != nil {
		return "", false, err
	}
	head, err := git.Run(ctx, mainPath, "rev-parse", "HEAD")
	return head, true, err
}

// Merge executes the confirmed local, manual or publication plan.
func Merge(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState, expectedFingerprint string) (map[string]any, error) {
	return MergeWithOptions(ctx, hctx, slug, state, expectedFingerprint, PlanOptions{})
}

// MergeWithOptions executes the confirmed plan with explicit PlanOptions.
func MergeWithOptions(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState, expectedFingerprint string, opts PlanOptions) (map[string]any, error) {
	ev := &core.FinishEvent{Slug: slug, Action: "merge", State: state}
	if err := hctx.Hooks.EmitBeforeFinish(ctx, hctx, ev); err != nil {
		return nil, err
	}
	info, err := PlanWithOptions(ctx, hctx, slug, state, opts)
	if err != nil {
		return nil, err
	}
	fp, err := Fingerprint(info)
	if err != nil {
		return nil, err
	}
	if fp != expectedFingerprint {
		return nil, errors.New("План изменился. Покажи новый план и запроси подтверждение.")
	}

	root := resolveClean(hctx.Root)
	git := hctx.Git
	mainPath, _ := info["main_path"].(string)
	filesMap, _ := info["files"].(map[string]string)
	paths := make([]string, 0, len(filesMap))
	for k := range filesMap {
		paths = append(paths, k)
	}
	sort.Strings(paths)

	if info["commit_artifacts"] == true {
		addArgs := append([]string{"add", "--"}, paths...)
		if _, err := git.Run(ctx, root, addArgs...); err != nil {
			return nil, err
		}
		diffCachedArgs := append([]string{"diff", "--cached", "--name-only", "--"}, paths...)
		if staged, err := git.Run(ctx, root, diffCachedArgs...); err != nil {
			return nil, err
		} else if staged != "" {
			commitArgs := append([]string{"commit", "--only", "-m", info["artifacts_message"].(string), "--"}, paths...)
			if _, err := git.Run(ctx, root, commitArgs...); err != nil {
				return nil, err
			}
		}
		if err := checkClean(ctx, git, root); err != nil {
			return nil, err
		}

	}
	current, err := PlanWithOptions(ctx, hctx, slug, state, opts)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"branch", "main_path", "main", "end", "default_branch", "finish_mode", "merge_strategy", "merge_message"} {
		if current[key] != info[key] {
			return nil, errors.New("Снимок изменился во время подготовки коммита.")
		}
	}
	if (info["commit_artifacts"] != true && current["source"] != info["source"]) || !equalJSON(current["files"], info["files"]) {
		return nil, errors.New("Снимок изменился во время подготовки коммита.")
	}

	if !equalJSON(current["repos"], info["repos"]) || !equalJSON(current["publish"], info["publish"]) {
		return nil, errors.New("План публикации изменился.")
	}
	if current["finish_mode"] != "local-merge" {
		return publish(ctx, hctx, slug, current)
	}
	var result map[string]any
	if isWS, _ := info["workspace"].(bool); isWS {

		curRepos, _ := current["repos"].(map[string]any)
		repoNames := make([]string, 0, len(curRepos))
		for name := range curRepos {
			repoNames = append(repoNames, name)
		}
		sort.Strings(repoNames)

		mergedRepos := map[string]any{}
		for _, name := range repoNames {
			rp, _ := curRepos[name].(map[string]any)
			rMain, _ := rp["main_path"].(string)
			rSource, _ := rp["source"].(string)
			rTree, _ := rp["tree"].(string)
			rDefault, _ := rp["default_branch"].(string)
			hasChanges, _ := rp["has_changes"].(bool)

			var commitSHA string
			rExpected, rLocal := expectedTargetPair(rp)
			if hasChanges {
				c, merr := mergeSingleRepo(ctx, git, rMain, rp["merge_message"].(string), rSource, rTree, rDefault, rp["merge_strategy"].(string), rExpected, rLocal)
				if merr != nil {
					return nil, formatMergedReposErr(merr, mergedRepos)
				}
				commitSHA = c
			} else {
				commitSHA = rExpected
				if rLocal != "" && rLocal != rExpected {
					checkout, cerr := targetCheckout(ctx, git, rMain, rDefault)
					if cerr != nil {
						return nil, formatMergedReposErr(cerr, mergedRepos)
					}
					if checkout == "" {
						if _, uerr := git.Run(ctx, rMain, "update-ref", "refs/heads/"+rDefault, rExpected, rLocal); uerr != nil {
							return nil, formatMergedReposErr(uerr, mergedRepos)
						}
					}
				}
			}
			mergedRepos[name] = map[string]any{
				"commit":         commitSHA,
				"merge_strategy": rp["merge_strategy"],
				"source":         rSource,
				"branch":         rp["branch"],
				"default_branch": rDefault, "target_branch": rDefault,
				"worktree":           rp["worktree"],
				"main_path":          rMain,
				"skipped_no_changes": !hasChanges,
			}
		}

		curSource, _ := current["source"].(string)
		curTree, _ := current["tree"].(string)
		defBranch, _ := info["default_branch"].(string)
		curMain, curLocal := expectedTargetPair(current)
		commitSHA, err := mergeSingleRepo(ctx, git, mainPath, info["merge_message"].(string), curSource, curTree, defBranch, info["merge_strategy"].(string), curMain, curLocal)
		if err != nil {
			return nil, err
		}
		checkout, err := targetCheckout(ctx, git, mainPath, defBranch)
		if err != nil {
			return nil, err
		}
		var syncedCommit string
		var wsSynced bool
		if checkout != "" {
			syncedCommit, wsSynced, err = syncWorkspaceAfterMerge(ctx, git, checkout, slug)
		}
		if err != nil {
			return nil, err
		}
		if syncedCommit != "" {
			commitSHA = syncedCommit
		}
		result = map[string]any{
			"commit":           commitSHA,
			"source":           curSource,
			"branch":           info["branch"],
			"default_branch":   defBranch,
			"worktree":         root,
			"workspace":        true,
			"workspace_synced": wsSynced,
			"repos":            mergedRepos,
		}
	} else {
		curSource, _ := current["source"].(string)
		curTree, _ := current["tree"].(string)
		curMain, curLocal := expectedTargetPair(current)
		commitSHA, err := mergeSingleRepo(ctx, git, mainPath, info["merge_message"].(string), curSource, curTree, info["default_branch"].(string), info["merge_strategy"].(string), curMain, curLocal)
		if err != nil {
			return nil, err
		}
		result = map[string]any{
			"commit":   commitSHA,
			"source":   curSource,
			"branch":   info["branch"],
			"worktree": root,
		}
	}

	result["target_branch"] = info["default_branch"]
	if hints, ok := current["backport_hints"]; ok {
		result["backport_hints"] = hints
	}
	result["default_branch"] = info["default_branch"]
	result["merge_strategy"] = info["merge_strategy"]
	result["commit_artifacts"] = info["commit_artifacts"]
	if curFiles, ok := current["files"].(map[string]string); ok && len(curFiles) > 0 {
		filesCopy := make(map[string]string, len(curFiles))
		for k, v := range curFiles {
			filesCopy[k] = v
		}
		result["files"] = filesCopy
	}
	return result, nil
}

// Cleanup verifies the merge commit in main, removes child worktrees, purges disposable
// ignored files, and asks Orca to delete the feature worktree and branch.
func Cleanup(ctx context.Context, hctx *core.Context, slug string, state *core.FlowState, expectedCommit string) (map[string]any, error) {
	prOpen := state != nil && state.Stage == "pr_open" && len(state.PRURLs) > 0
	if state == nil || (!prOpen && state.Stage != "merged") || expectedCommit == "" || state.Merged == nil {
		return nil, errors.New("Нужен подтверждённый SHA слияния или source открытого PR/MR.")
	}
	mergedCommit, _ := state.Merged["commit"].(string)
	if prOpen {
		mergedCommit, _ = state.Merged["source"].(string)
	}
	if expectedCommit != mergedCommit {
		return nil, errors.New("Нужен подтверждённый SHA слияния или source открытого PR/MR.")
	}
	root := resolveClean(hctx.Root)
	git := hctx.Git
	mergedWT, _ := state.Merged["worktree"].(string)
	mergedBranch, _ := state.Merged["branch"].(string)
	mergedSource, _ := state.Merged["source"].(string)
	curBranch, err := git.Run(ctx, root, "branch", "--show-current")
	if err != nil {
		return nil, err
	}
	curHead, err := git.Run(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	if resolveClean(mergedWT) != root || curBranch != mergedBranch || curHead != mergedSource {
		return nil, errors.New("Worktree изменился после слияния.")
	}
	targetBranch, _ := state.Merged["target_branch"].(string)
	if targetBranch == "" {
		targetBranch, _ = state.Merged["default_branch"].(string)
	}
	if targetBranch == "" {
		targetBranch = state.Target(hctx.Scope.DefaultBranch())
	}
	mergeStrategy, _ := state.Merged["merge_strategy"].(string)
	if anc, err := isAncestor(ctx, git, root, mergedSource, expectedCommit); err != nil || (!anc && mergeStrategy != "squash") {
		return nil, errors.New("Worktree изменился после слияния.")
	}
	remote := hctx.Config.EffectiveGit().Normalized().Remote
	if !prOpen {
		targetRef := core.ResolveTargetRef(ctx, git, root, targetBranch, remote)
		if anc, err := isAncestor(ctx, git, root, expectedCommit, targetRef); err != nil || !anc {
			return nil, errors.New("Коммит слияния не найден в основной ветке.")
		}
	}
	commitArtifacts := true
	if v, ok := state.Merged["commit_artifacts"].(bool); ok {
		commitArtifacts = v
	}
	var untrackedArtifacts []string
	if !commitArtifacts {
		untrackedArtifacts = findUntrackedFeatureArtifacts(ctx, git, root, slug)
		if err := verifyUntrackedArtifactHashes(root, untrackedArtifacts, state.Merged); err != nil {
			return nil, err
		}
	}
	if err := checkClean(ctx, git, root, excludeLiteralArgsFromList(untrackedArtifacts)...); err != nil {
		return nil, err
	}
	var wtInfo core.WorktreeInfo
	if hctx.Runtime != nil {
		wtInfo, err = hctx.Runtime.ShowWorktree(ctx, root)
		if err != nil {
			return nil, err
		}
		if resolveClean(wtInfo.Path) != root || strings.TrimPrefix(wtInfo.Branch, "refs/heads/") != mergedBranch {
			return nil, errors.New("Рантайм показал другой worktree.")
		}
	} else {
		showRes, err := hctx.Orca.JSON(ctx, root, "worktree", "show", "--worktree", "path:"+root)
		if err != nil {
			return nil, err
		}
		wt, _ := showRes["worktree"].(map[string]any)
		wtPath, _ := wt["path"].(string)
		wtBranch, _ := wt["branch"].(string)
		wtID, _ := wt["id"].(string)
		if resolveClean(wtPath) != root || strings.TrimPrefix(wtBranch, "refs/heads/") != mergedBranch {
			return nil, errors.New("Orca показала другой worktree.")
		}
		wtInfo = core.WorktreeInfo{ID: wtID, Path: resolveClean(wtPath), Branch: strings.TrimPrefix(wtBranch, "refs/heads/")}
	}

	ev := &core.FinishEvent{Slug: slug, Action: "cleanup", State: state}
	if err := hctx.Hooks.EmitBeforeFinish(ctx, hctx, ev); err != nil {
		return nil, err
	}

	isWS, _ := state.Merged["workspace"].(bool)
	if isWS || workspace.IsWorkspace(root) {
		var mergedRepos map[string]map[string]any
		if rawRepos, ok := state.Merged["repos"].(map[string]any); ok {
			mergedRepos = make(map[string]map[string]any, len(rawRepos))
			for k, v := range rawRepos {
				if m, ok := v.(map[string]any); ok {
					mergedRepos[k] = m
				}
			}
		}
		if _, err := workspace.RemoveMountedWorktrees(ctx, git, root, mergedRepos, !prOpen); err != nil {
			return nil, err
		}
	}
	remaining, err := worktree.PurgeDisposableIgnored(ctx, git, root)
	if err != nil {
		return nil, err
	}
	if len(remaining) > 0 {
		return nil, fmt.Errorf("В worktree есть игнорируемые файлы (%s). Сохрани их перед удалением. Слияние уже выполнено.", remaining[0])
	}
	if err := removeUntrackedFeatureArtifacts(root, slug, untrackedArtifacts); err != nil {
		return nil, err
	}

	// git branch -d checks main checkout's HEAD, which may differ from targetBranch.
	canDeleteBranch := !prOpen && mergeStrategy != "squash"
	removeRef := false
	var mainPath string
	if canDeleteBranch {
		mainPath, err = workspace.MainCheckout(ctx, git, root)
		if err != nil {
			return nil, err
		}
		mainBranch, _ := git.Run(ctx, mainPath, "branch", "--show-current")
		removeRef = state.TargetBranch != "" || mainBranch != targetBranch
	}
	if removeRef {
		// Detach HEAD before deleting the branch ref so an async worktree removal
		// does not see a dangling HEAD and dirty index ("all files A").
		if _, err := git.Run(ctx, root, "update-ref", "--no-deref", "HEAD", mergedSource); err != nil {
			return nil, err
		}
		if err := core.VerifyAndDeleteMergedRefForRemote(ctx, git, mainPath, mergedBranch, targetBranch, remote, mergedSource, expectedCommit, mergeStrategy); err != nil {
			_, _ = git.Run(ctx, root, "symbolic-ref", "HEAD", "refs/heads/"+mergedBranch)
			return nil, err
		}
	}
	var res map[string]any
	if hctx.Runtime != nil {
		res, err = hctx.Runtime.RemoveWorktree(ctx, root, wtInfo, canDeleteBranch && !removeRef)
	} else {
		args := []string{"worktree", "rm", "--worktree", "id:" + wtInfo.ID}
		if canDeleteBranch && !removeRef {
			args = append(args, "--delete-branch")
		}
		res, err = hctx.Orca.JSON(ctx, root, args...)
	}
	if err != nil {
		if removeRef {
			if _, statErr := os.Stat(root); statErr == nil {
				_, _ = git.Run(ctx, mainPath, "update-ref", "refs/heads/"+mergedBranch, mergedSource, "")
				_, _ = git.Run(ctx, root, "symbolic-ref", "HEAD", "refs/heads/"+mergedBranch)
			}
		}
		return nil, err
	}
	ev.Result = res
	_ = hctx.Hooks.EmitAfterCleanup(ctx, hctx, ev)
	return res, nil
}

func featureArtifactDirSafe(root, slug string) bool {
	if !core.ValidSlug(slug) {
		return false
	}
	cleanRoot := filepath.Clean(root)
	for _, seg := range []string{
		"docs",
		filepath.Join("docs", "features"),
		filepath.Join("docs", "features", slug),
	} {
		info, err := os.Lstat(filepath.Join(cleanRoot, seg))
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false
		}
	}
	return true
}

func pathWithinRoot(root, target string) bool {
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func mergedArtifactFiles(merged map[string]any) (map[string]string, bool) {
	if merged == nil {
		return nil, false
	}
	raw, ok := merged["files"]
	if !ok || raw == nil {
		return nil, false
	}
	switch m := raw.(type) {
	case map[string]string:
		return m, true
	case map[string]any:
		out := make(map[string]string, len(m))
		for k, v := range m {
			if s, ok := v.(string); ok {
				out[k] = s
			}
		}
		return out, true
	default:
		return nil, false
	}
}

func verifyUntrackedArtifactHashes(root string, untrackedArtifacts []string, merged map[string]any) error {
	expectedFiles, hasFiles := mergedArtifactFiles(merged)
	if !hasFiles {
		return nil
	}
	cleanRoot := filepath.Clean(root)
	for _, rel := range untrackedArtifacts {
		expectedDigest, ok := expectedFiles[rel]
		if !ok {
			return fmt.Errorf("Артефакт %s появился после подтверждения плана. Удали или перенеси его перед FLOW cleanup.", rel)
		}
		data, err := os.ReadFile(filepath.Join(cleanRoot, filepath.FromSlash(rel)))
		if err != nil {
			return fmt.Errorf("Не удалось проверить артефакт %s перед удалением: %w", rel, err)
		}
		if core.BytesDigest(data) != expectedDigest {
			return fmt.Errorf("Артефакт %s изменился после подтверждения плана. Проверь его перед FLOW cleanup.", rel)
		}
	}
	return nil
}

func findUntrackedFeatureArtifacts(ctx context.Context, git core.GitRunner, root, slug string) []string {
	if !featureArtifactDirSafe(root, slug) {
		return nil
	}
	cleanRoot := filepath.Clean(root)
	var out []string
	for _, name := range []string{"analysis", "spec", "implementation", "review", "summary"} {
		rel := filepath.ToSlash(filepath.Join("docs", "features", slug, name+".md"))
		full := filepath.Join(cleanRoot, filepath.FromSlash(rel))
		if !pathWithinRoot(cleanRoot, full) {
			continue
		}
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if tracked, err := git.Run(ctx, root, "ls-files", "--", rel); err != nil || strings.TrimSpace(tracked) != "" {
			continue
		}
		if staged, err := git.Run(ctx, root, "diff", "--cached", "--name-only", "--", rel); err != nil || strings.TrimSpace(staged) != "" {
			continue
		}
		out = append(out, rel)
	}
	return out
}

func excludeLiteralArgsFromList(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = ":(exclude,literal)" + p
	}
	return out
}

func removeUntrackedFeatureArtifacts(root, slug string, rels []string) error {
	if len(rels) == 0 {
		return nil
	}
	if !featureArtifactDirSafe(root, slug) {
		return fmt.Errorf("Небезопасный каталог артефактов для %q.", slug)
	}
	cleanRoot := filepath.Clean(root)
	for _, rel := range rels {
		full := filepath.Join(cleanRoot, filepath.FromSlash(rel))
		if !pathWithinRoot(cleanRoot, full) {
			return fmt.Errorf("Небезопасный путь артефакта %q.", rel)
		}
		info, err := os.Lstat(full)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("Артефакт %q не является обычным файлом.", rel)
		}
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	for _, dirRel := range []string{
		filepath.Join("docs", "features", slug),
		filepath.Join("docs", "features"),
		"docs",
	} {
		_ = os.Remove(filepath.Join(cleanRoot, dirRel))
	}
	return nil
}

func resolveClean(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	return abs
}

func expectedTargetPair(plan map[string]any) (string, string) {
	expected, _ := plan["main"].(string)
	local := expected
	if v, ok := plan["main_local"].(string); ok {
		local = v
	}
	return expected, local
}

func formatMergedReposErr(err error, mergedRepos map[string]any) error {
	var done []string
	for dn := range mergedRepos {
		done = append(done, dn)
	}
	sort.Strings(done)
	note := ""
	if len(done) > 0 {
		note = " Уже влиты: " + strings.Join(done, ", ") + "."
	}
	return fmt.Errorf("%w%s", err, note)
}

func equalJSON(a, b any) bool {
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ja) == string(jb)
}
