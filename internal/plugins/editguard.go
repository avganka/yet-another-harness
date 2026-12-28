package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

// ManualEdit represents a single file change detected between snapshots.
type ManualEdit struct {
	Status string // Git diff-tree status letter: A, M, D, T, ...
	Path   string // Slash-normalized path relative to repository root.
}

var manualEditStatusLabels = map[string]string{
	"A": "добавлен",
	"M": "изменён",
	"D": "удалён",
	"T": "изменён",
}

// EditGuardPlugin tracks working-tree snapshots via a private GIT_INDEX_FILE and `git write-tree`
// (without touching the user's branch, staging area, or stash) so manual edits made by the user
// between agent stages are detected and explicitly communicated to the next role in PromptDynamic.
type EditGuardPlugin struct{}

func NewEditGuardPlugin() *EditGuardPlugin { return &EditGuardPlugin{} }
func (p *EditGuardPlugin) Name() string    { return "editguard" }

func (p *EditGuardPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnPrepareDispatch(15, p.detectManualEdits)
	ctx.Hooks.OnValidateDone(95, p.captureAfterAgent)
	ctx.Hooks.OnAfterTransition(95, p.cleanupOnCancel)
	ctx.Hooks.OnAfterCleanup(95, p.cleanupAfterFinish)
	ctx.Hooks.OnPromptDynamic(46, p.injectManualEdits)
	return nil
}

type snapshotTarget struct {
	Key   string
	Label string
	Path  string
}

func editGuardTargets(hctx *core.Context, state *core.FlowState) []snapshotTarget {
	if hctx.Scope == nil || !hctx.Scope.IsWorkspace() {
		return []snapshotTarget{{Key: "root", Path: hctx.Root}}
	}
	targets := []snapshotTarget{{Key: "workspace", Label: "workspace", Path: hctx.Root}}
	seen := map[string]bool{filepath.Clean(hctx.Root): true}
	for _, t := range hctx.Scope.Targets(state, nil, "", "") {
		cleanPath := filepath.Clean(t.Path)
		if cleanPath == "" || seen[cleanPath] {
			continue
		}
		seen[cleanPath] = true
		targets = append(targets, snapshotTarget{Key: t.Name, Label: t.Name, Path: t.Path})
	}
	return targets
}

func (p *EditGuardPlugin) detectManualEdits(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if hctx == nil || hctx.Git == nil || ev == nil || ev.State == nil || ev.Slug == "" {
		return nil
	}
	if ev.Action == "fallback" {
		// Unfinished edits from the interrupted/rate-limited agent are not user manual edits.
		return nil
	}
	oldTrees := ev.State.SnapshotTrees
	newTrees := make(map[string]string)
	var lines []string

	for _, target := range editGuardTargets(hctx, ev.State) {
		newTree, ok := TakeWorktreeSnapshot(ctx, hctx.Git, target.Path, ev.Slug)
		if !ok {
			continue
		}
		newTrees[target.Key] = newTree
		oldTree := oldTrees[target.Key]
		if oldTree == "" || oldTree == newTree {
			continue
		}
		if !snapshotTreeExists(ctx, hctx.Git, target.Path, oldTree) {
			continue
		}
		edits, err := DiffWorktreeSnapshots(ctx, hctx.Git, target.Path, oldTree, newTree)
		if err != nil || len(edits) == 0 {
			continue
		}
		for _, e := range edits {
			label := manualEditStatusLabels[e.Status]
			if label == "" {
				label = e.Status
			}
			pathLabel := e.Path
			if target.Label != "" {
				pathLabel = fmt.Sprintf("[%s] %s", target.Label, e.Path)
			}
			lines = append(lines, fmt.Sprintf("%s: %s", label, pathLabel))
		}
	}

	if len(newTrees) > 0 {
		ev.State.SnapshotTrees = newTrees
	}
	ev.State.ManualEdits = nil
	if len(lines) == 0 {
		return nil
	}
	sort.Strings(lines)
	ev.State.ManualEdits = lines
	ev.Warnings = append(ev.Warnings,
		fmt.Sprintf("EditGuard: обнаружены ручные правки между этапами (%d): %s — переданы агенту, чтобы он их учёл и не откатывал.",
			len(lines), strings.Join(lines, ", ")))
	return nil
}

func (p *EditGuardPlugin) captureAfterAgent(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if hctx == nil || hctx.Git == nil || ev == nil || ev.State == nil || ev.Slug == "" {
		return nil
	}
	newTrees := make(map[string]string)
	for _, target := range editGuardTargets(hctx, ev.State) {
		if tree, ok := TakeWorktreeSnapshot(ctx, hctx.Git, target.Path, ev.Slug); ok {
			newTrees[target.Key] = tree
		}
	}
	if len(newTrees) > 0 {
		ev.State.SnapshotTrees = newTrees
		ev.State.ManualEdits = nil
	}
	return nil
}

func (p *EditGuardPlugin) cleanupOnCancel(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if hctx == nil || hctx.Git == nil || ev == nil || ev.Slug == "" || ev.NextStage != "cancelled" {
		return nil
	}
	removeSnapshotIndexes(ctx, hctx, ev.State, ev.Slug)
	return nil
}

func (p *EditGuardPlugin) cleanupAfterFinish(ctx context.Context, hctx *core.Context, ev *core.FinishEvent) error {
	if hctx == nil || hctx.Git == nil || ev == nil || ev.Slug == "" {
		return nil
	}
	removeSnapshotIndexes(ctx, hctx, ev.State, ev.Slug)
	return nil
}

func removeSnapshotIndexes(ctx context.Context, hctx *core.Context, state *core.FlowState, slug string) {
	for _, target := range editGuardTargets(hctx, state) {
		if gitDir, err := hctx.Git.Run(ctx, target.Path, "rev-parse", "--absolute-git-dir"); err == nil && gitDir != "" {
			_ = os.Remove(filepath.Join(gitDir, fmt.Sprintf("agent-flow-%s.snapshot.index", slug)))
		}
	}
}

func (p *EditGuardPlugin) injectManualEdits(_ context.Context, _ *core.Context, ev *core.PromptEvent) error {
	if ev == nil || ev.State == nil || len(ev.State.ManualEdits) == 0 {
		return nil
	}
	if ev.Role != "builder" && ev.Role != "reviewer" {
		return nil
	}
	var b strings.Builder
	b.WriteString("[EditGuard] Пользователь вручную изменил файлы между этапами. Это намеренные правки — учитывай их и не откатывай:")
	for _, line := range ev.State.ManualEdits {
		if strings.TrimSpace(line) == "" {
			continue
		}
		b.WriteString("\n- ")
		b.WriteString(line)
	}
	ev.AddDynamic("manual-edits", 46, b.String())
	return nil
}

// TakeWorktreeSnapshot captures the current working tree (respecting .gitignore) into a
// git tree object using an isolated GIT_INDEX_FILE inside <git-dir>.
// It never touches the user's real index, branch, or stash.
func TakeWorktreeSnapshot(ctx context.Context, git core.GitRunner, root, slug string) (string, bool) {
	if git == nil || root == "" || slug == "" {
		return "", false
	}
	gitDir, err := git.Run(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil || gitDir == "" {
		return "", false
	}
	indexPath := filepath.Join(gitDir, fmt.Sprintf("agent-flow-%s.snapshot.index", slug))
	env := []string{"GIT_INDEX_FILE=" + indexPath}

	if _, statErr := os.Stat(indexPath); os.IsNotExist(statErr) {
		// Seed private index from HEAD if repo has commits; ignore errors on unborn HEAD.
		_, _, _, _ = git.RunWithEnv(ctx, root, env, "", "read-tree", "HEAD")
	}

	if _, _, code, err := git.RunWithEnv(ctx, root, env, "", "add", "-A", "--", "."); err != nil || code != 0 {
		// Index may be stale after git gc — reset once and retry.
		_ = os.Remove(indexPath)
		_, _, _, _ = git.RunWithEnv(ctx, root, env, "", "read-tree", "HEAD")
		if _, _, code2, err2 := git.RunWithEnv(ctx, root, env, "", "add", "-A", "--", "."); err2 != nil || code2 != 0 {
			return "", false
		}
	}

	stdout, _, code, err := git.RunWithEnv(ctx, root, env, "", "write-tree")
	if err != nil || code != 0 {
		return "", false
	}
	treeSHA := strings.TrimSpace(stdout)
	if treeSHA == "" {
		return "", false
	}
	return treeSHA, true
}

func snapshotTreeExists(ctx context.Context, git core.GitRunner, root, sha string) bool {
	if sha == "" {
		return false
	}
	out, _, code, err := git.RunWithEnv(ctx, root, nil, "", "cat-file", "-t", sha)
	return err == nil && code == 0 && strings.TrimSpace(out) == "tree"
}

// DiffWorktreeSnapshots returns sorted file-level changes between two git tree objects.
func DiffWorktreeSnapshots(ctx context.Context, git core.GitRunner, root, oldTree, newTree string) ([]ManualEdit, error) {
	if oldTree == "" || newTree == "" || oldTree == newTree {
		return nil, nil
	}
	raw, err := git.RunRaw(ctx, root, "diff-tree", "--no-commit-id", "--no-renames", "-r", "--name-status", "-z", oldTree, newTree)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(raw, "\x00")
	var edits []ManualEdit
	for i := 0; i+1 < len(parts); {
		status := parts[i]
		if status == "" {
			i++
			continue
		}
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			if i+2 >= len(parts) {
				break
			}
			edits = append(edits, ManualEdit{Status: "M", Path: filepath.ToSlash(parts[i+2])})
			i += 3
			continue
		}
		path := filepath.ToSlash(parts[i+1])
		edits = append(edits, ManualEdit{Status: status[:1], Path: path})
		i += 2
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].Path < edits[j].Path })
	return edits, nil
}
