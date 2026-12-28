package ext

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

type identity struct{ Role, Slug string }

func stageRole(stage string) string {
	switch stage {
	case "reviewing":
		return "reviewer"
	case "building", "fixing", "syncing":
		return "builder"
	case "ready", "accepted", "blocked", "changes", "fixed", "limit", "pr_open", "prepared":
		return "planner"
	default:
		return ""
	}
}

// A mounted service has its own Git metadata, while FLOW stores its stage
// in the owning workspace. Connector configuration and trust remain local to
// the service checkout.
func workspaceFlowGitDirs(ctx context.Context, git core.GitRunner, root string) ([]string, error) {
	root = core.ResolveClean(root)
	var dirs []string
	for dir := root; filepath.Dir(dir) != dir; {
		dir = filepath.Dir(dir)
		if !workspace.IsWorkspace(dir) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		cfg, err := workspace.LoadConfig(ctx, git, dir)
		if err != nil {
			return nil, fmt.Errorf("resolve connector policy for workspace %s: %w", dir, err)
		}
		rel, err := filepath.Rel(core.ResolveClean(filepath.Join(dir, cfg.ReposDir)), root)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			continue
		}
		name, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		if _, registered := cfg.Repos[name]; !registered {
			continue
		}
		gitDir, err := git.Run(ctx, dir, "rev-parse", "--absolute-git-dir")
		if err != nil {
			return nil, err
		}
		gitDir = core.ResolveClean(gitDir)
		if !slices.Contains(dirs, gitDir) {
			dirs = append(dirs, gitDir)
		}
	}
	return dirs, nil
}

func activeIdentity(store core.StateStore, gitDir string) (identity, error) {
	entries, err := os.ReadDir(gitDir)
	if err != nil {
		return identity{}, err
	}
	var active identity
	for _, entry := range entries {
		slug, ok := strings.CutPrefix(entry.Name(), "agent-flow-")
		if !ok || !strings.HasSuffix(slug, ".json") {
			continue
		}
		slug = strings.TrimSuffix(slug, ".json")
		if !core.ValidSlug(slug) {
			continue
		}
		// Other harness metadata uses the same prefix but has no stage.
		st, err := store.Load(filepath.Join(gitDir, entry.Name()))
		if err != nil {
			return identity{}, err
		}
		role := stageRole(st.Stage)
		if role == "" {
			switch st.Stage {
			case "", "new", "merged", "cancelled":
				continue
			default:
				return identity{}, fmt.Errorf("FORBIDDEN: unknown flow stage")
			}
		}
		if active.Role != "" {
			return identity{}, fmt.Errorf("FORBIDDEN: ambiguous active feature in worktree")
		}
		active = identity{Role: role, Slug: slug}
	}
	return active, nil
}

func (s *Service) activeStage() (identity, error) {
	store := s.stateStore()
	var active identity
	for _, gitDir := range append([]string{s.GitDir}, s.workspaceStateDirs...) {
		id, err := activeIdentity(store, gitDir)
		if err != nil {
			return identity{}, err
		}
		if id.Role == "" {
			continue
		}
		if active.Role != "" {
			return identity{}, fmt.Errorf("FORBIDDEN: ambiguous active feature in worktree")
		}
		active = id
	}
	return active, nil
}

func (s *Service) identity(c Connector) (identity, error) {
	active, err := s.activeStage()
	if err != nil {
		return identity{}, err
	}
	if active.Role == "" {
		for _, role := range []string{"researcher", "planner"} {
			if slices.Contains(c.Roles, role) {
				return identity{Role: role}, nil
			}
		}
	}
	if !slices.Contains(c.Roles, active.Role) {
		return identity{}, fmt.Errorf("FORBIDDEN: connector %q is unavailable in the current flow stage", c.Name)
	}
	return active, nil
}

func (s *Service) doctorIdentity(c Connector) (identity, error) {
	active, err := s.activeStage()
	if err != nil {
		return identity{}, err
	}
	if active.Role != "" {
		if !slices.Contains(c.Roles, active.Role) {
			return identity{}, fmt.Errorf("FORBIDDEN: connector %q is unavailable in the current flow stage", c.Name)
		}
		return active, nil
	}
	if len(c.Roles) > 0 {
		return identity{Role: c.Roles[0]}, nil
	}
	return identity{Role: "doctor"}, nil
}

func (c Connector) grantsRead() bool {
	return c.Permissions == nil || c.Permissions.Read
}

func (c Connector) grantsWrite() bool {
	return c.Permissions != nil && c.Permissions.Write
}

func (c Connector) writes(action string) bool {
	if c.Kind == "http" {
		if c.Publication != "" && (action == createChangeRequest || action == createTag) {
			return true
		}
		method := c.Actions[action].Method
		return method != "" && method != "GET" && method != "HEAD"
	}
	return matchesAction(c.WriteActions, action)
}

func matchesAction(globs []string, action string) bool {
	return slices.ContainsFunc(globs, func(pattern string) bool {
		match, _ := path.Match(pattern, action)
		return match
	})
}

func (c Connector) allows(action string) bool {
	if !validAction(action) || matchesAction(c.DenyActions, action) || !matchesAction(c.AllowActions, action) {
		return false
	}
	if c.writes(action) {
		return c.grantsWrite()
	}
	return c.grantsRead()
}
