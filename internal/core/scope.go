package core

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// RepoTarget describes one writable repository participating in a feature.
type RepoTarget struct {
	Name            string
	Path            string
	Branch          string
	BaseSHA         string
	EndSHA          string
	DefaultBranch   string
	TargetBranch    string
	WorkType        string
	Kind            string
	PreviewCommand  string
	MainPath        string
	IsWorkspaceRoot bool
	FallbackChecks  []string
	FallbackTimeout int
}

// EffectiveTarget returns TargetBranch when set, falling back to DefaultBranch.
func (t RepoTarget) EffectiveTarget() string {
	if t.TargetBranch != "" {
		return t.TargetBranch
	}
	return t.DefaultBranch
}

// ReadonlyTarget describes a repository mounted in a workspace that is NOT
// listed as affected by the current feature and must remain unmodified.
type ReadonlyTarget struct {
	Name         string
	Path         string
	ExpectedHead string
}

// RepoScope unifies single-repo and multi-repo workspace operations so core
// transitions and gate plugins do not branch on `if isWorkspace`.
type RepoScope interface {
	IsWorkspace() bool
	Root() string
	DefaultBranch() string
	Targets(state *FlowState, endMap map[string]string, singleBase, singleEnd string) []RepoTarget
	ReadonlyTargets(state *FlowState) []ReadonlyTarget
	ResolveEnds(ctx context.Context, git GitRunner, rawValue string, state *FlowState) (endMap map[string]string, canonical string, err error)
	MergeCommandHint(state *FlowState, branch string) string
}

// SingleRepoScope implements RepoScope for a standard single-repository project.
type SingleRepoScope struct {
	root          string
	defaultBranch string
}

// NewSingleRepoScope creates a SingleRepoScope for root.
func NewSingleRepoScope(root, defaultBranch string) *SingleRepoScope {
	if strings.TrimSpace(defaultBranch) == "" {
		defaultBranch = "main"
	}
	return &SingleRepoScope{
		root:          filepath.Clean(root),
		defaultBranch: defaultBranch,
	}
}

func (s *SingleRepoScope) IsWorkspace() bool     { return false }
func (s *SingleRepoScope) Root() string          { return s.root }
func (s *SingleRepoScope) DefaultBranch() string { return s.defaultBranch }

func (s *SingleRepoScope) Targets(state *FlowState, _ map[string]string, singleBase, singleEnd string) []RepoTarget {
	var targetBranch, workType string
	if state != nil {
		targetBranch = state.TargetBranch
		workType = state.WorkType
	}
	return []RepoTarget{
		{
			Name:            "repo",
			Path:            s.root,
			BaseSHA:         singleBase,
			EndSHA:          singleEnd,
			DefaultBranch:   s.defaultBranch,
			TargetBranch:    targetBranch,
			WorkType:        workType,
			IsWorkspaceRoot: true,
			FallbackTimeout: 120,
		},
	}
}

func (s *SingleRepoScope) ReadonlyTargets(_ *FlowState) []ReadonlyTarget {
	return nil
}

func (s *SingleRepoScope) ResolveEnds(ctx context.Context, git GitRunner, rawValue string, _ *FlowState) (map[string]string, string, error) {
	trimmed := strings.TrimSpace(rawValue)
	if trimmed == "" {
		return nil, "", nil
	}
	if git != nil {
		full, err := git.Run(ctx, s.root, "rev-parse", "--verify", trimmed+"^{commit}")
		if err != nil {
			return nil, "", err
		}
		return nil, full, nil
	}
	return nil, trimmed, nil
}

func (s *SingleRepoScope) MergeCommandHint(state *FlowState, branch string) string {
	target := s.defaultBranch
	if state != nil {
		target = state.Target(target)
	}
	return fmt.Sprintf("git merge %s (в ветку %s)", target, branch)
}
