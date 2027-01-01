package agentrt

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/role"
	"yah/internal/worktree"
)

// OrcaRuntime implements core.Runtime with all Orca-exclusive features:
// managed worktrees, persistent multi-tab role chats, multi-provider quota fallback,
// async push notifications to Planner, and embedded browser preview tabs.
type OrcaRuntime struct {
	Git  core.GitRunner
	Orca core.OrcaClient
}

func NewOrcaRuntime(git core.GitRunner, orca core.OrcaClient) *OrcaRuntime {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	if orca == nil {
		orca = core.NewExecOrcaClient()
	}
	return &OrcaRuntime{Git: git, Orca: orca}
}

func (r *OrcaRuntime) Name() string { return "orca" }

func (r *OrcaRuntime) Capabilities() core.Capabilities {
	return core.Capabilities{
		InteractiveChats: true,
		QuotaSelection:   true,
		EmbeddedBrowser:  true,
		NativeResume:     true,
		HeadlessDispatch: false,
		ManagedWorktrees: true,
	}
}

func (r *OrcaRuntime) PrepareWorktree(ctx context.Context, req core.WorktreeRequest) (core.WorktreeInfo, error) {
	payload, err := worktree.Prepare(ctx, r.Git, r.Orca, worktree.PrepareOptions{
		Repository:        req.Repository,
		Slug:              req.Slug,
		Ticket:            req.Ticket,
		Base:              req.Base,
		Branch:            req.Branch,
		BranchTemplate:    req.BranchTemplate,
		TargetBranch:      req.TargetBranch,
		FetchBeforeBranch: req.FetchBeforeBranch,
		Remote:            req.Remote,
		Existing:          req.Existing,
		Activate:          req.Activate,
		DefaultBranchFn:   req.DefaultBranchFn,
	})
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	id, _ := payload["worktree_id"].(string)
	path, _ := payload["worktree"].(string)
	branch, _ := payload["branch"].(string)
	head, _ := payload["head"].(string)
	created, _ := payload["created"].(bool)
	return core.WorktreeInfo{
		ID:      id,
		Path:    path,
		Branch:  branch,
		Head:    head,
		Created: created,
		Runtime: "orca",
	}, nil
}

func (r *OrcaRuntime) ShowWorktree(ctx context.Context, root string) (core.WorktreeInfo, error) {
	top, err := r.Git.Run(ctx, root, "rev-parse", "--show-toplevel")
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	if resolved, err := filepath.EvalSymlinks(top); err == nil {
		top = resolved
	}
	head, err := r.Git.Run(ctx, top, "rev-parse", "HEAD")
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	showRes, err := r.Orca.JSON(ctx, top, "worktree", "show", "--worktree", "path:"+top)
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	wt, _ := showRes["worktree"].(map[string]any)
	wtID, _ := wt["id"].(string)
	wtPath, _ := wt["path"].(string)
	if resolved, err := filepath.EvalSymlinks(wtPath); err == nil {
		wtPath = resolved
	}
	wtBranch, _ := wt["branch"].(string)
	wtBranch = strings.TrimPrefix(wtBranch, "refs/heads/")
	return core.WorktreeInfo{
		ID:      wtID,
		Path:    wtPath,
		Branch:  wtBranch,
		Head:    head,
		Runtime: "orca",
	}, nil
}

func (r *OrcaRuntime) RemoveWorktree(ctx context.Context, root string, wt core.WorktreeInfo, deleteBranch bool) (map[string]any, error) {
	args := []string{"worktree", "rm", "--worktree", "id:" + wt.ID}
	if deleteBranch {
		args = append(args, "--delete-branch")
	}
	return r.Orca.JSON(ctx, root, args...)
}

func (r *OrcaRuntime) FindPlannerSession(ctx context.Context, root, slug string) (string, error) {
	listing, err := r.Orca.JSON(ctx, root, "agent", "list", "--worktree", "path:"+root)
	if err != nil {
		return "", err
	}
	planner, err := role.RoleChat(listing, "planner", slug, "")
	if err != nil {
		return "", err
	}
	if planner == nil {
		return "", errors.New("Не найден чат Planner.")
	}
	sid, _ := planner["orcaSessionId"].(string)
	return sid, nil
}

func (r *OrcaRuntime) NotifyPlanner(ctx context.Context, root, _, plannerSessionID, message string) error {
	_, err := r.Orca.JSON(ctx, root, "agent", "send", "orca_session_id:"+plannerSessionID, "--text", message)
	return err
}

func (r *OrcaRuntime) DispatchRole(
	ctx context.Context,
	hctx *core.Context,
	req core.DispatchRequest,
	buildPrompt func(reuse bool) (string, error),
) (core.DispatchResult, error) {
	wtRoot := req.Worktree.Path
	wtID := req.Worktree.ID
	selector := "id:" + wtID

	listing, err := r.Orca.JSON(ctx, wtRoot, "agent", "list", "--worktree", selector)
	if err != nil {
		return core.DispatchResult{}, err
	}
	chat, err := role.RoleChat(listing, req.Role, req.Slug, wtID)
	if err != nil {
		return core.DispatchResult{}, err
	}
	installed, limits := role.HostLimits(ctx, r.Orca, wtRoot, selector)
	sessions := role.LoadSessions(ctx, r.Git, wtRoot)
	nowMs := req.NowMs
	if nowMs <= 0 {
		nowMs = hctx.Now().UnixMilli()
	}

	var archivedID, fallbackFrom string
	var candidates []role.ModelCandidate
	modelKey := role.ModelKey(req.Role, req.Quick)

	if chat != nil {
		rawAgent, _ := chat["agent"].(string)
		curAgent := core.NormalizeAgentID(rawAgent)
		curModel := role.ResolveChatModel(chat, sessions, req.Role)
		agentMissing := installed != nil && !installed[curAgent]
		unavailable, peak, _ := role.QuotaUsage(curAgent, curModel, limits, nowMs)
		exhausted := agentMissing || unavailable || peak >= role.QuotaLimitPercent

		if req.Fresh && !req.Reuse && !req.Fallback && !exhausted {
			candidates, err = role.SelectCandidates(modelKey, installed, limits, nil, nil, nowMs, hctx.Config)
			if err != nil {
				return core.DispatchResult{}, err
			}
			archiveName := role.NextArchiveTitle(listing, req.Title, "round")
			sid, _ := chat["orcaSessionId"].(string)
			if _, err := r.Orca.JSON(ctx, wtRoot, "chat", "rename", "--session", sid, "--name", archiveName); err != nil {
				return core.DispatchResult{}, err
			}
			archivedID = sid
			chat = nil
		} else if req.Fallback || exhausted {
			prefix := req.Title + " (fallback-"
			tried := map[role.ModelPair]bool{}
			if agents, ok := listing["agents"].([]any); ok {
				for _, item := range agents {
					if a, ok := item.(map[string]any); ok {
						if t, _ := a["title"].(string); strings.HasPrefix(t, prefix) {
							ag, _ := a["agent"].(string)
							ag = core.NormalizeAgentID(ag)
							tried[role.ModelPair{Agent: ag, Model: role.ResolveChatModel(a, sessions, req.Role)}] = true
						}
					}
				}
			}
			exclude := map[role.ModelPair]bool{}
			if curModel != "" {
				exclude[role.ModelPair{Agent: curAgent, Model: curModel}] = true
			}
			candidates, err = role.SelectCandidates(modelKey, installed, limits, exclude, tried, nowMs, hctx.Config)
			if err != nil {
				return core.DispatchResult{}, err
			}
			archiveName := role.NextArchiveTitle(listing, req.Title, "fallback")
			sid, _ := chat["orcaSessionId"].(string)
			if _, err := r.Orca.JSON(ctx, wtRoot, "chat", "rename", "--session", sid, "--name", archiveName); err != nil {
				return core.DispatchResult{}, err
			}
			archivedID = sid
			if curModel == "" {
				curModel = "unknown"
			}
			fallbackFrom = fmt.Sprintf("%s/%s", curAgent, curModel)
			chat = nil
		}
	} else {
		candidates, err = role.SelectCandidates(modelKey, installed, limits, nil, nil, nowMs, hctx.Config)
		if err != nil {
			return core.DispatchResult{}, err
		}
	}

	reuseChat := chat != nil
	prompt, err := buildPrompt(reuseChat)
	if err != nil {
		return core.DispatchResult{}, err
	}
	promptFile, _ := writePromptArtifact(ctx, r.Git, wtRoot, req.Slug, req.Role, prompt)

	if reuseChat {
		sid, _ := chat["orcaSessionId"].(string)
		if _, err := r.Orca.JSON(ctx, wtRoot, "agent", "send", "orca_session_id:"+sid, "--text", prompt); err != nil {
			return core.DispatchResult{}, err
		}
		return core.DispatchResult{
			SessionID:      sid,
			Reused:         true,
			RequestedModel: nil,
			Delivery:       "sent",
			PromptFile:     promptFile,
		}, nil
	}

	result, err := r.launchChat(ctx, hctx, req, selector, listing, candidates, prompt)
	if err != nil {
		return core.DispatchResult{}, err
	}
	result.ArchivedID = archivedID
	result.FallbackFrom = fallbackFrom
	result.FreshContext = archivedID != "" && fallbackFrom == "" && req.Fresh
	result.PromptFile = promptFile
	return result, nil
}

func (r *OrcaRuntime) launchChat(ctx context.Context, hctx *core.Context, req core.DispatchRequest,
	selector string, listing map[string]any, candidates []role.ModelCandidate, prompt string,
) (core.DispatchResult, error) {
	wtRoot := req.Worktree.Path
	beforeIDs := extractOrcaSessionIDs(listing)
	var launchRes map[string]any
	var chosen role.ModelCandidate
	var lastErr error
	for idx, cand := range candidates {
		args := []string{"agent", "launch", "--worktree", selector, "--surface", "chat",
			"--agent", cand.Agent}
		if cand.Model != "" {
			args = append(args, "--model", cand.Model)
		}
		if cand.Effort != "" {
			args = append(args, "--effort", cand.Effort)
		}
		if !req.Dispatched {
			args = append(args, "--focus")
		}
		args = append(args, "--prompt", prompt)
		res, lerr := r.Orca.JSON(ctx, wtRoot, args...)
		if lerr == nil {
			launchRes = res
			chosen = cand
			lastErr = nil
			break
		}
		lastErr = lerr
		after, aerr := r.Orca.JSON(ctx, wtRoot, "agent", "list", "--worktree", selector)
		if aerr == nil && hasNewOrcaSession(beforeIDs, extractOrcaSessionIDs(after)) {
			return core.DispatchResult{}, lerr
		}
		if idx+1 >= len(candidates) {
			return core.DispatchResult{}, lerr
		}
		if hctx.Stderr != nil {
			fmt.Fprintf(hctx.Stderr, "Переключаю %s с %s/%s на резервную модель: %v\n", req.Role, cand.Agent, cand.Model, lerr)
		}
	}
	if lastErr != nil || launchRes == nil {
		if lastErr != nil {
			return core.DispatchResult{}, lastErr
		}
		return core.DispatchResult{}, &role.ChatSelectionError{Msg: fmt.Sprintf("Не удалось выбрать модель для %s.", req.Role)}
	}

	outcome, _ := launchRes["outcome"].(map[string]any)
	kind, _ := outcome["kind"].(string)
	sid, _ := outcome["sessionId"].(string)
	if kind != "structured" || sid == "" {
		return core.DispatchResult{}, fmt.Errorf("Проверь запуск в %s. Orca не подтвердила чат, не повторяй автоматически.", wtRoot)
	}
	role.SaveSession(ctx, r.Git, wtRoot, sid, chosen.Agent, chosen.Model, chosen.Effort)
	if _, err := r.Orca.JSON(ctx, wtRoot, "chat", "rename", "--session", sid, "--name", req.Title); err != nil {
		return core.DispatchResult{}, fmt.Errorf("Чат %s создан. Назови его «%s» перед повтором. %w", sid, req.Title, err)
	}
	status := "unknown"
	if promptMeta, ok := launchRes["prompt"].(map[string]any); ok {
		if s, _ := promptMeta["outcome"].(string); s != "" {
			status = s
		}
	}
	if warn, _ := launchRes["warning"].(string); warn != "" && hctx.Stderr != nil {
		fmt.Fprintln(hctx.Stderr, warn)
	}

	return core.DispatchResult{
		SessionID:      sid,
		Reused:         false,
		RequestedModel: chosen.Model,
		Delivery:       status,
	}, nil
}

// OpenConversation starts a focused interactive Orca chat tab in root.
// Uses configured planner role_models when present, otherwise queries live Orca models
// or falls back to launching the first installed Orca agent without hardcoded model IDs.
func (r *OrcaRuntime) OpenConversation(ctx context.Context, root string, cfg core.GateConfig, title, prompt string) error {
	selector := "path:" + root
	listing, err := r.Orca.JSON(ctx, root, "agent", "list", "--worktree", selector)
	if err != nil {
		return err
	}
	installed, limits := role.HostLimits(ctx, r.Orca, root, selector)
	var candidates []role.ModelCandidate
	if len(role.CandidatesForRole("planner", cfg)) > 0 {
		candidates, err = role.SelectCandidates("planner", installed, limits, nil, nil, 0, cfg)
		if err != nil {
			return err
		}
	} else {
		if discovered, _ := DiscoverModels(ctx, r.Orca, "orca"); len(discovered) > 0 {
			live := make([]role.ModelCandidate, 0, len(discovered))
			for _, m := range discovered {
				if m.Agent == "" || m.ID == "" {
					continue
				}
				live = append(live, role.ModelCandidate{Agent: m.Agent, Model: m.ID, Effort: m.DefaultEffort})
			}
			if selected, serr := role.SelectCandidatesFromList("planner", live, installed, limits, nil, nil, 0); serr == nil {
				candidates = selected
			}
		}
		if len(candidates) == 0 && len(installed) > 0 {
			agents := make([]string, 0, len(installed))
			for ag, ok := range installed {
				if ok && ag != "" {
					agents = append(agents, ag)
				}
			}
			sort.Strings(agents)
			for _, ag := range agents {
				candidates = append(candidates, role.ModelCandidate{Agent: ag})
			}
		}
		if len(candidates) == 0 {
			return &role.ChatSelectionError{Msg: "Не найдено ни одного установленного агента в Orca. Проверь `orca agent installed` или настрой role_models в .yah.json."}
		}
	}
	hctx := core.NewContext(root, r.Git, r.Orca, nil, nil, cfg)
	req := core.DispatchRequest{Role: "planner", Title: title, Worktree: core.WorktreeInfo{Path: root}}
	if _, err := r.launchChat(ctx, hctx, req, selector, listing, candidates, prompt); err != nil {
		return err
	}
	fmt.Printf("Продолжайте в чате «%s» в Orca.\n", title)
	return nil
}

func (r *OrcaRuntime) OpenPreview(ctx context.Context, root, targetURL, existingPageID string) (bool, string, string) {
	showRes, err := r.Orca.JSON(ctx, root, "worktree", "show", "--worktree", "path:"+root)
	if err != nil {
		return false, "", err.Error()
	}
	wt, _ := showRes["worktree"].(map[string]any)
	wtID, _ := wt["id"].(string)
	selector := "id:" + wtID
	if existingPageID != "" {
		if _, err := r.Orca.JSON(ctx, root, "browser", "goto", "--page", existingPageID, "--url", targetURL, "--worktree", selector); err == nil {
			return true, existingPageID, ""
		}
	}
	created, err := r.Orca.JSON(ctx, root, "browser", "tab", "create", "--url", targetURL, "--worktree", selector)
	if err != nil {
		return false, "", err.Error()
	}
	var pageID string
	for _, key := range []string{"browserPageId", "pageId", "id"} {
		if v, _ := created[key].(string); v != "" {
			pageID = v
			break
		}
	}
	if pageID == "" {
		if tab, ok := created["tab"].(map[string]any); ok {
			pageID, _ = tab["browserPageId"].(string)
		}
	}
	return true, pageID, ""
}

func extractOrcaSessionIDs(listing map[string]any) map[string]bool {
	out := map[string]bool{}
	if agents, ok := listing["agents"].([]any); ok {
		for _, item := range agents {
			if row, ok := item.(map[string]any); ok {
				if sid, _ := row["orcaSessionId"].(string); sid != "" {
					out[sid] = true
				}
			}
		}
	}
	return out
}

func hasNewOrcaSession(before, after map[string]bool) bool {
	for id := range after {
		if !before[id] {
			return true
		}
	}
	return false
}
