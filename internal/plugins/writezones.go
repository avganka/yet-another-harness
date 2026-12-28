package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

// WriteZonesPlugin enforces strict write-zone boundaries uniformly across
// single-repo and multi-repo workspaces via core.RepoScope.
type WriteZonesPlugin struct{}

func NewWriteZonesPlugin() *WriteZonesPlugin { return &WriteZonesPlugin{} }
func (p *WriteZonesPlugin) Name() string     { return "writezones" }

func (p *WriteZonesPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnPrepareDispatch(10, p.recordZoneDigests)
	ctx.Hooks.OnValidateDone(10, p.validate)
	return nil
}

func (p *WriteZonesPlugin) recordZoneDigests(_ context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if ev.State == nil || ev.Slug == "" {
		return nil
	}
	watched := []string{"analysis.md", "spec.md", "review.md"}
	if ev.Role == "reviewer" {
		watched = []string{"analysis.md", "spec.md", "implementation.md"}
	}
	folder := filepath.Join(hctx.Root, "docs", "features", ev.Slug)
	digests := make(map[string]string, len(watched))
	for _, name := range watched {
		dig, exists, err := core.FileDigest(filepath.Join(folder, name))
		if err != nil {
			return err
		}
		if exists {
			digests[fmt.Sprintf("docs/features/%s/%s", ev.Slug, name)] = dig
		}
	}
	ev.State.ZoneDigests = digests
	return nil
}

func (p *WriteZonesPlugin) validate(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	role := "builder"
	if ev.FromStage == "reviewing" {
		role = "reviewer"
	}
	return CheckWriteZones(ctx, hctx.Git, hctx.Scope, ev.Slug, role, ev.State, ev.EndMap, ev.BaseSHA, ev.EndSHA)
}

// CheckWriteZones validates write-zone boundaries for builder or reviewer over RepoScope.
func CheckWriteZones(
	ctx context.Context,
	git core.GitRunner,
	scope core.RepoScope,
	slug, role string,
	state *core.FlowState,
	endMap map[string]string,
	singleBase, singleEnd string,
) error {
	root := scope.Root()
	featurePrefix := fmt.Sprintf("docs/features/%s/", slug)
	targets := scope.Targets(state, endMap, singleBase, singleEnd)
	readonly := scope.ReadonlyTargets(state)

	var expectedDigests map[string]string
	if state != nil {
		expectedDigests = state.ZoneDigests
	}

	switch role {
	case "builder":
		forbidden := map[string]bool{
			featurePrefix + "spec.md":     true,
			featurePrefix + "analysis.md": true,
			featurePrefix + "review.md":   true,
			featurePrefix + "summary.md":  true,
		}
		for _, target := range targets {
			if !target.IsWorkspaceRoot {
				continue
			}
			committed, err := git.Lines(ctx, target.Path, "diff", "--name-only", target.BaseSHA+".."+target.EndSHA)
			if err != nil {
				return err
			}
			var violated []string
			for _, rel := range committed {
				if forbidden[rel] {
					violated = append(violated, rel)
				}
			}
			if len(violated) > 0 {
				sort.Strings(violated)
				return fmt.Errorf("Нарушение зоны записи Builder (закоммичены чужие артефакты): %s.", strings.Join(violated, ", "))
			}
		}
		if err := verifyZoneDigests(root, "Builder", expectedDigests); err != nil {
			return err
		}
		return checkReadonlyParallel(ctx, git, readonly, "Builder")

	case "reviewer":
		dirtyRoot, err := core.StatusPaths(ctx, git, root)
		if err != nil {
			return err
		}
		// analysis.md, spec.md, implementation.md stay untracked until FLOW finish and
		// are protected byte-for-byte by ZoneDigests; review.md is Reviewer's output.
		// Any other file (including summary.md or code files) is forbidden.
		allowedArtifacts := map[string]bool{
			featurePrefix + "analysis.md":       true,
			featurePrefix + "spec.md":           true,
			featurePrefix + "implementation.md": true,
			featurePrefix + "review.md":         true,
		}
		var badDirty []string
		for _, p := range dirtyRoot {
			if !allowedArtifacts[p] {
				badDirty = append(badDirty, p)
			}
		}
		if len(badDirty) > 0 {
			if len(badDirty) > 5 {
				badDirty = badDirty[:5]
			}
			return fmt.Errorf("Нарушение зоны записи Reviewer (изменены файлы вне review.md): %s.", strings.Join(badDirty, ", "))
		}
		if err := verifyZoneDigests(root, "Reviewer", expectedDigests); err != nil {
			return err
		}

		// Verify all target repos in parallel (bounded concurrency).
		errs := make([]error, len(targets))
		sem := make(chan struct{}, 8)
		var wg sync.WaitGroup
		for i, t := range targets {
			wg.Add(1)
			sem <- struct{}{}
			go func(idx int, target core.RepoTarget) {
				defer wg.Done()
				defer func() { <-sem }()
				head, err := git.Run(ctx, target.Path, "rev-parse", "HEAD")
				if err != nil {
					errs[idx] = err
					return
				}
				if head != target.EndSHA {
					if scope.IsWorkspace() {
						errs[idx] = fmt.Errorf("Нарушение зоны записи Reviewer: HEAD репо «%s» изменился во время ревью.", target.Name)
					} else {
						errs[idx] = fmt.Errorf("Нарушение зоны записи Reviewer: HEAD изменился во время ревью.")
					}
					return
				}
				if !target.IsWorkspaceRoot {
					dirty, err := core.StatusPaths(ctx, git, target.Path)
					if err != nil {
						errs[idx] = err
						return
					}
					if len(dirty) > 0 {
						if len(dirty) > 5 {
							dirty = dirty[:5]
						}
						errs[idx] = fmt.Errorf("Нарушение зоны записи Reviewer: изменены файлы в репо «%s»: %s.", target.Name, strings.Join(dirty, ", "))
					}
				}
			}(i, t)
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return err
			}
		}
		return checkReadonlyParallel(ctx, git, readonly, "Reviewer")

	default:
		return fmt.Errorf("Неизвестная роль для проверки зоны записи: %s.", role)
	}
}

func verifyZoneDigests(root, roleLabel string, expected map[string]string) error {
	if len(expected) == 0 {
		return nil
	}
	keys := make([]string, 0, len(expected))
	for k := range expected {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		want := expected[rel]
		if want == "" {
			continue
		}
		actual, exists, err := core.FileDigest(filepath.Join(root, rel))
		if err != nil {
			return err
		}
		if !exists || actual != want {
			return fmt.Errorf("Нарушение зоны записи %s: файл %s был изменён.", roleLabel, rel)
		}
	}
	return nil
}

func checkReadonlyParallel(ctx context.Context, git core.GitRunner, targets []core.ReadonlyTarget, roleLabel string) error {
	if len(targets) == 0 {
		return nil
	}
	errs := make([]error, len(targets))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, ro := range targets {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, target core.ReadonlyTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			info, err := os.Stat(target.Path)
			if err != nil || !info.IsDir() {
				return
			}
			head, err := git.Run(ctx, target.Path, "rev-parse", "HEAD")
			if err != nil {
				errs[idx] = err
				return
			}
			if head != target.ExpectedHead {
				if roleLabel == "Reviewer" {
					errs[idx] = fmt.Errorf("Нарушение зоны записи Reviewer: изменён read-only репозиторий «%s».", target.Name)
				} else {
					errs[idx] = fmt.Errorf("Нарушение зоны записи Builder: не указанный в spec.md репозиторий «%s» получил коммиты.", target.Name)
				}
				return
			}
			dirty, err := core.StatusPaths(ctx, git, target.Path)
			if err != nil {
				errs[idx] = err
				return
			}
			if len(dirty) > 0 {
				if roleLabel == "Reviewer" {
					errs[idx] = fmt.Errorf("Нарушение зоны записи Reviewer: изменён read-only репозиторий «%s».", target.Name)
				} else {
					if len(dirty) > 5 {
						dirty = dirty[:5]
					}
					errs[idx] = fmt.Errorf("Нарушение зоны записи Builder: изменены файлы в не указанном в spec.md репо «%s»: %s.", target.Name, strings.Join(dirty, ", "))
				}
			}
		}(i, ro)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
