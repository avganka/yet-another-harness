package workspace

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"yah/internal/core"
)

// WorkspaceRepoScope implements core.RepoScope for a multi-repo workspace.
type WorkspaceRepoScope struct {
	root string
	cfg  Config
}

// NewWorkspaceRepoScope creates a RepoScope backed by workspace.json.
func NewWorkspaceRepoScope(root string, cfg Config) *WorkspaceRepoScope {
	return &WorkspaceRepoScope{
		root: resolveClean(root),
		cfg:  cfg,
	}
}

func (s *WorkspaceRepoScope) Config() Config        { return s.cfg }
func (s *WorkspaceRepoScope) IsWorkspace() bool     { return true }
func (s *WorkspaceRepoScope) Root() string          { return s.root }
func (s *WorkspaceRepoScope) DefaultBranch() string { return s.cfg.DefaultBranch }

func (s *WorkspaceRepoScope) Targets(state *core.FlowState, endMap map[string]string, _, _ string) []core.RepoTarget {
	if state == nil || len(state.Repos) == 0 {
		return nil
	}
	names := make([]string, 0, len(state.Repos))
	for name := range state.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	targets := make([]core.RepoTarget, 0, len(names))
	for _, name := range names {
		rs := state.Repos[name]
		endSHA := ""
		if endMap != nil {
			endSHA = endMap[name]
		} else if state.ReposEnd != nil {
			endSHA = state.ReposEnd[name]
		}
		var fallbackChecks []string
		var kind, previewCmd string
		fallbackTimeout := 120
		mainPath := rs.MainPath
		if entry, ok := s.cfg.Repos[name]; ok {
			fallbackChecks = entry.RoutineChecks
			kind = entry.Kind
			previewCmd = entry.PreviewCommand
			if entry.TimeoutSeconds > 0 {
				fallbackTimeout = entry.TimeoutSeconds
			}
			if mainPath == "" {
				mainPath = entry.MainPath
			}
		}
		targets = append(targets, core.RepoTarget{
			Name:            name,
			Path:            RepoWorktreePath(s.root, s.cfg, name),
			Branch:          rs.Branch,
			BaseSHA:         rs.Base,
			EndSHA:          endSHA,
			DefaultBranch:   rs.DefaultBranch,
			TargetBranch:    rs.TargetBranch,
			WorkType:        rs.WorkType,
			Kind:            kind,
			PreviewCommand:  previewCmd,
			MainPath:        mainPath,
			IsWorkspaceRoot: name == WorkspaceRepoName,
			FallbackChecks:  fallbackChecks,
			FallbackTimeout: fallbackTimeout,
		})
	}
	return targets
}

func (s *WorkspaceRepoScope) ReadonlyTargets(state *core.FlowState) []core.ReadonlyTarget {
	if state == nil || len(state.ReadonlyHeads) == 0 {
		return nil
	}
	names := make([]string, 0, len(state.ReadonlyHeads))
	for name := range state.ReadonlyHeads {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]core.ReadonlyTarget, 0, len(names))
	for _, name := range names {
		out = append(out, core.ReadonlyTarget{
			Name:         name,
			Path:         RepoWorktreePath(s.root, s.cfg, name),
			ExpectedHead: state.ReadonlyHeads[name],
		})
	}
	return out
}

func (s *WorkspaceRepoScope) ResolveEnds(ctx context.Context, git core.GitRunner, rawValue string, state *core.FlowState) (map[string]string, string, error) {
	parsed, err := ParseRepoSHAs(rawValue)
	if err != nil {
		return nil, "", err
	}
	expected := map[string]bool{}
	expectedList := []string{}
	if state != nil {
		for name := range state.Repos {
			expected[name] = true
			expectedList = append(expectedList, name)
		}
	}
	sort.Strings(expectedList)
	if len(parsed) != len(expected) {
		return nil, "", fmt.Errorf("Ожидались SHA ровно для репозиториев: %s.", strings.Join(expectedList, ", "))
	}
	for name := range parsed {
		if !expected[name] {
			return nil, "", fmt.Errorf("Ожидались SHA ровно для репозиториев: %s.", strings.Join(expectedList, ", "))
		}
	}
	resolved := make(map[string]string, len(parsed))
	for _, name := range expectedList {
		wt := RepoWorktreePath(s.root, s.cfg, name)
		full, err := git.Run(ctx, wt, "rev-parse", "--verify", parsed[name]+"^{commit}")
		if err != nil {
			return nil, "", err
		}
		resolved[name] = full
	}
	return resolved, FormatRepoSHAs(resolved), nil
}

func (s *WorkspaceRepoScope) MergeCommandHint(state *core.FlowState, _ string) string {
	if state == nil || len(state.Repos) == 0 {
		return ""
	}
	names := make([]string, 0, len(state.Repos))
	for name := range state.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	cmds := make([]string, len(names))
	for i, name := range names {
		rs := state.Repos[name]
		if name == WorkspaceRepoName {
			cmds[i] = fmt.Sprintf("git merge %s", rs.Target())
		} else {
			cmds[i] = fmt.Sprintf("git -C %s/%s merge %s", s.cfg.ReposDir, name, rs.Target())
		}
	}
	return strings.Join(cmds, "; ")
}
