package core

import (
	"context"
	"time"
)

// Capabilities declares optional host-specific features supported by a Runtime.
// Base workflow features (state machine, gates, plugins, prompt cache, multi-repo)
// work identically across every runtime; host-specific extras stay scoped to their adapter.
type Capabilities struct {
	InteractiveChats bool `json:"interactive_chats"` // Persistent multi-tab role chats + async push notifications (Orca)
	QuotaSelection   bool `json:"quota_selection"`   // Host rate-limit inspection + automatic model fallback (Orca)
	EmbeddedBrowser  bool `json:"embedded_browser"`  // In-app browser tab preview (Orca)
	NativeResume     bool `json:"native_resume"`     // Continuing an existing role session by ID
	HeadlessDispatch bool `json:"headless_dispatch"` // Running Builder/Reviewer synchronously via CLI subprocess
	ManagedWorktrees bool `json:"managed_worktrees"` // Host-managed worktrees (Orca); false means pure `git worktree`
}

// WorktreeInfo describes a resolved or newly created feature Git worktree.
type WorktreeInfo struct {
	ID      string `json:"worktree_id"`
	Path    string `json:"worktree"`
	Branch  string `json:"branch"`
	Head    string `json:"head"`
	Created bool   `json:"created"`
	Runtime string `json:"runtime,omitempty"`
}

// ToMap converts WorktreeInfo to the JSON payload map used by CLI outputs.
func (w WorktreeInfo) ToMap() map[string]any {
	out := map[string]any{
		"worktree_id": w.ID,
		"worktree":    w.Path,
		"branch":      w.Branch,
		"head":        w.Head,
		"created":     w.Created,
	}
	if w.Runtime != "" {
		out["runtime"] = w.Runtime
	}
	return out
}

// WorktreeRequest configures finding or creating a feature worktree via Runtime.
type WorktreeRequest struct {
	TargetBranch      string
	Repository        string
	Slug              string
	Ticket            string
	Base              string
	Branch            string
	BranchTemplate    string
	FetchBeforeBranch bool
	Remote            string
	Existing          bool
	Activate          bool
	DefaultBranchFn   func(root string) (string, error)
}

// DispatchRequest carries role launch parameters to Runtime.DispatchRole.
type DispatchRequest struct {
	Role        string
	Slug        string
	Worktree    WorktreeInfo
	Title       string
	Dispatched  bool // true when dispatched by FLOW (builder/reviewer)
	Quick       bool
	Fallback    bool
	Fresh       bool
	Reuse       bool
	State       *FlowState
	NowMs       int64
	StepTimeout time.Duration
	IdleTimeout time.Duration
}

// DispatchResult captures the outcome of launching or messaging a role session.
type DispatchResult struct {
	SessionID      string      `json:"session"`
	Reused         bool        `json:"reused"`
	RequestedModel any         `json:"requested_model"`
	Delivery       string      `json:"delivery"` // "sent" | "submitted" | "delivered" | "queued" | "completed" | "printed" | "journaled"
	ArchivedID     string      `json:"archived_session,omitempty"`
	FallbackFrom   string      `json:"fallback_from,omitempty"`
	FreshContext   bool        `json:"fresh_context,omitempty"`
	PromptFile     string      `json:"prompt_file,omitempty"`
	Output         string      `json:"output,omitempty"`
	Usage          *TokenUsage `json:"usage,omitempty"`
}

// Runtime abstracts host-specific execution (Orca, OpenCode CLI, Codex CLI, Claude Code CLI, or Manual).
type Runtime interface {
	Name() string
	Capabilities() Capabilities

	PrepareWorktree(ctx context.Context, req WorktreeRequest) (WorktreeInfo, error)
	ShowWorktree(ctx context.Context, root string) (WorktreeInfo, error)
	RemoveWorktree(ctx context.Context, root string, wt WorktreeInfo, deleteBranch bool) (map[string]any, error)

	FindPlannerSession(ctx context.Context, root, slug string) (string, error)
	NotifyPlanner(ctx context.Context, root, slug, plannerSessionID, message string) error
	DispatchRole(ctx context.Context, hctx *Context, req DispatchRequest, buildPrompt func(reuse bool) (string, error)) (DispatchResult, error)

	OpenPreview(ctx context.Context, root, url, existingPageID string) (opened bool, pageID string, errMsg string)
}

// ConversationOpener is optionally implemented by runtimes that can launch an
// interactive user conversation (an Orca chat tab or an interactive CLI session).
type ConversationOpener interface {
	OpenConversation(ctx context.Context, root string, cfg GateConfig, title, prompt string) error
}
