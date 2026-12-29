package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// RepoState holds per-repository state inside multi-repo FlowState.
type RepoState struct {
	TargetBranch  string `json:"target_branch,omitempty"`
	WorkType      string `json:"work_type,omitempty"`
	Base          string `json:"base"`
	Branch        string `json:"branch"`
	DefaultBranch string `json:"default_branch"`
	MainPath      string `json:"main_path"`
}

// DismissedIssue records a review finding explicitly accepted as-is by the user/Planner
// so Reviewer does not raise it again on subsequent review rounds.
type DismissedIssue struct {
	Issue  string `json:"issue"`
	Reason string `json:"reason,omitempty"`
}

// FlowState persists the locked feature state machine in .git/orca-<slug>.json.
type FlowState struct {
	TargetBranch string            `json:"target_branch,omitempty"`
	WorkType     string            `json:"work_type,omitempty"`
	RepoTargets  map[string]string `json:"repo_targets,omitempty"`
	SyncTargets  map[string]string `json:"sync_targets,omitempty"`
	SyncStrategy string            `json:"sync_strategy,omitempty"`
	ReviewBase   string            `json:"review_base,omitempty"`
	PRURLs       map[string]string `json:"pr_urls,omitempty"`

	Stage                 string               `json:"stage,omitempty"`
	Ticket                string               `json:"ticket,omitempty"`
	Packs                 []string             `json:"packs,omitempty"`
	Fixes                 int                  `json:"fixes,omitempty"`
	Fallbacks             int                  `json:"fallbacks,omitempty"`
	Spec                  string               `json:"spec,omitempty"`
	Rev                   string               `json:"rev,omitempty"`
	End                   string               `json:"end,omitempty"`
	PrevEnd               string               `json:"prev_end,omitempty"`
	Implementation        string               `json:"implementation,omitempty"`
	Approved              string               `json:"approved,omitempty"`
	Report                string               `json:"report,omitempty"`
	ReviewedSpec          string               `json:"reviewed_spec,omitempty"`
	Planner               string               `json:"planner,omitempty"`
	Token                 string               `json:"token,omitempty"`
	ZoneDigests           map[string]string    `json:"zone_digests,omitempty"`
	SnapshotTrees         map[string]string    `json:"snapshot_trees,omitempty"`
	ManualEdits           []string             `json:"manual_edits,omitempty"`
	SyncBaseEnd           string               `json:"sync_base_end,omitempty"`
	SyncBaseRepos         map[string]string    `json:"sync_base_repos,omitempty"`
	LastReviewIssues      []string             `json:"last_review_issues,omitempty"`
	DismissedReviewIssues []DismissedIssue     `json:"dismissed_review_issues,omitempty"`
	RepeatedRejection     bool                 `json:"repeated_rejection,omitempty"`
	Repos                 map[string]RepoState `json:"repos,omitempty"`
	ReposEnd              map[string]string    `json:"repos_end,omitempty"`
	PrevReposEnd          map[string]string    `json:"prev_repos_end,omitempty"`
	ReadonlyHeads         map[string]string    `json:"readonly_heads,omitempty"`
	Merged                map[string]any       `json:"merged,omitempty"`
}

// EffectiveStage returns "new" when Stage is empty.
func (s FlowState) EffectiveStage() string {
	if s.Stage == "" {
		return "new"
	}
	return s.Stage
}

// Clone makes a deep copy of FlowState via JSON round-trip.
func (s FlowState) Clone() FlowState {
	data, err := json.Marshal(s)
	if err != nil {
		return s
	}
	var out FlowState
	_ = json.Unmarshal(data, &out)
	return out
}

// PublicMap serializes FlowState into a JSON-compatible map without the secret token.
func (s FlowState) PublicMap() map[string]any {
	data, err := json.Marshal(s)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil || out == nil {
		return map[string]any{}
	}
	delete(out, "token")
	return out
}

// StateStore abstracts locked reading and atomic saving of FlowState.
type StateStore interface {
	StatePath(ctx context.Context, root, slug string) (string, error)
	Load(path string) (FlowState, error)
	SaveAtomic(path string, state FlowState) error
	WithLock(ctx context.Context, root, slug string, fn func(state *FlowState, save func(nextStage string) error) error) error
}

// FileStateStore stores FlowState in <git-dir>/orca-<slug>.json with flock protection.
type FileStateStore struct {
	Git GitRunner
}

// NewFileStateStore returns a FileStateStore using the provided GitRunner.
func NewFileStateStore(git GitRunner) *FileStateStore {
	return &FileStateStore{Git: git}
}

func (s *FileStateStore) StatePath(ctx context.Context, root, slug string) (string, error) {
	gitDir, err := s.Git.Run(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	return filepath.Join(gitDir, fmt.Sprintf("yah-%s.json", slug)), nil
}

func (s *FileStateStore) Load(path string) (FlowState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return FlowState{}, nil
		}
		return FlowState{}, err
	}
	var st FlowState
	if err := json.Unmarshal(data, &st); err != nil {
		return FlowState{}, fmt.Errorf("повреждён файл состояния %s: %w", path, err)
	}
	return st, nil
}

func (s *FileStateStore) SaveAtomic(path string, state FlowState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, data, 0o600)
}

func (s *FileStateStore) WithLock(ctx context.Context, root, slug string, fn func(state *FlowState, save func(nextStage string) error) error) error {
	path, err := s.StatePath(ctx, root, slug)
	if err != nil {
		return err
	}
	lockPath := path[:len(path)-len(filepath.Ext(path))] + ".lock"
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer lockFile.Close()

	if err := FlockExclusive(lockFile); err != nil {
		return err
	}
	defer FlockUnlock(lockFile)

	state, err := s.Load(path)
	if err != nil {
		return err
	}
	save := func(nextStage string) error {
		state.Stage = nextStage
		return s.SaveAtomic(path, state)
	}
	return fn(&state, save)
}

func (s FlowState) Target(fallback string) string {
	if s.TargetBranch != "" {
		return s.TargetBranch
	}
	return fallback
}

func (r RepoState) Target() string {
	if r.TargetBranch != "" {
		return r.TargetBranch
	}
	return r.DefaultBranch
}

// TaskSelection carries service overrides until the spec identifies affected services.
type TaskSelection struct {
	WorkType, TargetBranch string
	RepoTargets            map[string]string
}

func (sel TaskSelection) Remember(ctx context.Context, store StateStore, root, slug, ticket string) error {
	if sel.WorkType == "" && sel.TargetBranch == "" && len(sel.RepoTargets) == 0 {
		return RememberTicket(ctx, store, root, slug, ticket)
	}
	return store.WithLock(ctx, root, slug, func(s *FlowState, save func(string) error) error {
		if s.WorkType != "" && s.WorkType != sel.WorkType || s.TargetBranch != "" && s.TargetBranch != sel.TargetBranch {
			return fmt.Errorf("для %s уже выбраны --type %s --target %s", slug, s.WorkType, s.TargetBranch)
		}
		if ticket != "" {
			if s.Ticket != "" && s.Ticket != ticket {
				return fmt.Errorf("для %s уже задан тикет %s", slug, s.Ticket)
			}
			s.Ticket = ticket
		}
		s.WorkType, s.TargetBranch = sel.WorkType, sel.TargetBranch
		for name, target := range sel.RepoTargets {
			if s.RepoTargets == nil {
				s.RepoTargets = map[string]string{}
			}
			if old := s.Repos[name].Target(); old != "" && old != target {
				return fmt.Errorf("для %s уже выбрана цель %s", name, old)
			}
			s.RepoTargets[name] = target
		}
		return save(s.EffectiveStage())
	})
}
