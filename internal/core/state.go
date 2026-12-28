package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// RepoState holds per-repository state inside multi-repo FlowState.
type RepoState struct {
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
	SyncTargets  map[string]string `json:"sync_targets,omitempty"`
	SyncStrategy string            `json:"sync_strategy,omitempty"`
	ReviewBase   string            `json:"review_base,omitempty"`
	PRURLs       map[string]string `json:"pr_urls,omitempty"`

	Stage             string               `json:"stage,omitempty"`
	Ticket            string               `json:"ticket,omitempty"`
	Fixes             int                  `json:"fixes,omitempty"`
	Fallbacks         int                  `json:"fallbacks,omitempty"`
	Spec              string               `json:"spec,omitempty"`
	Rev               string               `json:"rev,omitempty"`
	End               string               `json:"end,omitempty"`
	PrevEnd           string               `json:"prev_end,omitempty"`
	Implementation    string               `json:"implementation,omitempty"`
	Approved          string               `json:"approved,omitempty"`
	Report            string               `json:"report,omitempty"`
	ReviewedSpec      string               `json:"reviewed_spec,omitempty"`
	Planner           string               `json:"planner,omitempty"`
	Token             string               `json:"token,omitempty"`
	ZoneDigests           map[string]string    `json:"zone_digests,omitempty"`
	SnapshotTrees         map[string]string    `json:"snapshot_trees,omitempty"`
	ManualEdits           []string             `json:"manual_edits,omitempty"`
	SyncBaseEnd           string               `json:"sync_base_end,omitempty"`
	SyncBaseRepos     map[string]string    `json:"sync_base_repos,omitempty"`
	LastReviewIssues      []string             `json:"last_review_issues,omitempty"`
	DismissedReviewIssues []DismissedIssue     `json:"dismissed_review_issues,omitempty"`
	RepeatedRejection     bool                 `json:"repeated_rejection,omitempty"`
	Repos             map[string]RepoState `json:"repos,omitempty"`
	ReposEnd          map[string]string    `json:"repos_end,omitempty"`
	PrevReposEnd      map[string]string    `json:"prev_repos_end,omitempty"`
	ReadonlyHeads     map[string]string    `json:"readonly_heads,omitempty"`
	Merged            map[string]any       `json:"merged,omitempty"`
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
	return filepath.Join(gitDir, fmt.Sprintf("agent-flow-%s.json", slug)), nil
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

	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)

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
