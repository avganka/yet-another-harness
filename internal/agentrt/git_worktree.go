package agentrt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"yah/internal/core"
	"yah/internal/workspace"
	"yah/internal/worktree"
)

// gitWorktreeManager provides pure `git worktree` lifecycle operations for
// all non-Orca runtimes (OpenCode, Codex, Claude, Manual).
type gitWorktreeManager struct {
	git         core.GitRunner
	runtimeName string
}

func (m gitWorktreeManager) PrepareWorktree(ctx context.Context, req core.WorktreeRequest) (core.WorktreeInfo, error) {
	if !core.ValidSlug(req.Slug) {
		return core.WorktreeInfo{}, errors.New("Имя фичи должно состоять из строчных латинских букв, цифр и дефисов.")
	}
	repoPath := expandHome(req.Repository)
	absRepo, err := filepath.Abs(repoPath)
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	if r, err := filepath.EvalSymlinks(absRepo); err == nil {
		absRepo = r
	}
	top, err := m.git.Run(ctx, absRepo, "rev-parse", "--show-toplevel")
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	if r, err := filepath.EvalSymlinks(top); err == nil {
		top = r
	}
	branchArg := strings.TrimSpace(req.Branch)
	if branchArg == "" {
		g := core.GitConfig{BranchTemplate: req.BranchTemplate}
		branchArg = g.RenderBranchName(req.Slug, req.Ticket)
	}
	branch, err := m.git.Run(ctx, top, "check-ref-format", "--branch", branchArg)
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	defaultBranch := "main"
	if req.DefaultBranchFn != nil {
		if db, err := req.DefaultBranchFn(top); err == nil && db != "" {
			defaultBranch = db
		}
	}
	target := req.TargetBranch
	if target == "" {
		target = defaultBranch
	}
	if err := core.ValidateFeatureBranchTarget(branch, target, defaultBranch); err != nil {
		return core.WorktreeInfo{}, err
	}

	// Check if a git worktree already exists for this branch.
	existingPath, err := findGitWorktreeForBranch(ctx, m.git, top, branch)
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	created := existingPath == ""
	wtPath := existingPath

	if created {
		if !req.Existing && (req.FetchBeforeBranch || req.DefaultBranchFn != nil || req.TargetBranch != "") {
			req.Base, err = core.ResolveTargetBase(ctx, m.git, top, req.FetchBeforeBranch, req.Remote, target, req.Base)
			if err != nil {
				return core.WorktreeInfo{}, err
			}
		}
		if req.Existing {
			return core.WorktreeInfo{}, fmt.Errorf("Worktree для %s ещё нет.", branch)
		}
		mainPath, err := workspace.MainCheckout(ctx, m.git, top)
		if err != nil {
			mainPath = top
		}
		wtBaseDir := strings.TrimSpace(os.Getenv("YAH_WORKTREE_DIR"))
		if wtBaseDir == "" {
			wtBaseDir = filepath.Join(filepath.Dir(mainPath), filepath.Base(mainPath)+"--worktrees")
		}
		if err := os.MkdirAll(wtBaseDir, 0o755); err != nil {
			return core.WorktreeInfo{}, err
		}
		wtPath = filepath.Join(wtBaseDir, req.Slug)

		branchExists, _ := m.git.Run(ctx, top, "for-each-ref", "--format=%(refname)", "refs/heads/"+branch)
		if branchExists != "" {
			return core.WorktreeInfo{}, fmt.Errorf("Ветка %s уже существует в Git. Удали её или привяжи worktree вручную.", branch)
		}
		args := []string{"worktree", "add", "--quiet", "-b", branch, wtPath}
		if req.Base != "" {
			baseCommit, err := m.git.Run(ctx, top, "rev-parse", "--verify", "--end-of-options", req.Base+"^{commit}")
			if err != nil {
				return core.WorktreeInfo{}, err
			}
			args = append(args, baseCommit)
		} else {
			revList, err := m.git.Run(ctx, top, "rev-list", "--max-count=1", "--all")
			if err != nil || revList == "" {
				return core.WorktreeInfo{}, errors.New("Создай первый Git-коммит перед созданием worktree.")
			}
		}
		if _, err := m.git.Run(ctx, top, args...); err != nil {
			return core.WorktreeInfo{}, err
		}
		if r, err := filepath.EvalSymlinks(wtPath); err == nil {
			wtPath = r
		}
	}

	sourceRoot := top
	if mainPath, merr := workspace.MainCheckout(ctx, m.git, top); merr == nil && mainPath != "" {
		sourceRoot = mainPath
	}
	if _, err := worktree.CopyIncludedFiles(ctx, m.git, sourceRoot, wtPath); err != nil {
		return core.WorktreeInfo{}, err
	}

	head, err := m.git.Run(ctx, wtPath, "rev-parse", "HEAD")
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	return core.WorktreeInfo{
		ID:      wtPath,
		Path:    wtPath,
		Branch:  branch,
		Head:    head,
		Created: created,
		Runtime: m.runtimeName,
	}, nil
}

func (m gitWorktreeManager) ShowWorktree(ctx context.Context, root string) (core.WorktreeInfo, error) {
	top, err := m.git.Run(ctx, root, "rev-parse", "--show-toplevel")
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	if r, err := filepath.EvalSymlinks(top); err == nil {
		top = r
	}
	branch, _ := m.git.Run(ctx, top, "branch", "--show-current")
	if branch == "" {
		branch = "HEAD"
	}
	head, err := m.git.Run(ctx, top, "rev-parse", "HEAD")
	if err != nil {
		return core.WorktreeInfo{}, err
	}
	return core.WorktreeInfo{
		ID:      top,
		Path:    top,
		Branch:  branch,
		Head:    head,
		Runtime: m.runtimeName,
	}, nil
}

func (m gitWorktreeManager) RemoveWorktree(ctx context.Context, root string, wt core.WorktreeInfo, deleteBranch bool) (map[string]any, error) {
	mainPath, err := workspace.MainCheckout(ctx, m.git, root)
	if err != nil {
		return nil, err
	}
	if _, err := m.git.Run(ctx, mainPath, "worktree", "remove", wt.Path); err != nil {
		return nil, err
	}
	if deleteBranch && wt.Branch != "" && wt.Branch != "HEAD" {
		if _, err := m.git.Run(ctx, mainPath, "branch", "-d", wt.Branch); err != nil {
			return nil, err
		}
	}
	// Prune parent --worktrees container if now empty.
	parent := filepath.Dir(wt.Path)
	if strings.HasSuffix(filepath.Base(parent), "--worktrees") {
		if entries, err := os.ReadDir(parent); err == nil && len(entries) == 0 {
			_ = os.Remove(parent)
		}
	}
	return map[string]any{
		"removed": true,
		"runtime": m.runtimeName,
		"worktree": map[string]any{
			"id":     wt.ID,
			"path":   wt.Path,
			"branch": wt.Branch,
		},
	}, nil
}

func findGitWorktreeForBranch(ctx context.Context, git core.GitRunner, root, branch string) (string, error) {
	raw, err := git.RunRaw(ctx, root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", err
	}
	wantRef := "refs/heads/" + branch
	var matches []string
	for _, block := range strings.Split(raw, "\x00\x00") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		var wtPath, wtBranch string
		for _, field := range strings.Split(block, "\x00") {
			if strings.HasPrefix(field, "worktree ") {
				wtPath = strings.TrimPrefix(field, "worktree ")
			} else if strings.HasPrefix(field, "branch ") {
				wtBranch = strings.TrimPrefix(field, "branch ")
			}
		}
		if wtPath != "" && wtBranch == wantRef {
			if r, err := filepath.EvalSymlinks(wtPath); err == nil {
				wtPath = r
			}
			matches = append(matches, wtPath)
		}
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("Найдено несколько Git worktree для ветки %s.", branch)
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return "", nil
}

// appendLocalEvent records a planner notification to <git-dir>/orca-<slug>-events.jsonl
// and prints it to stderr for non-Orca runtimes (where Planner is the caller).
func appendLocalEvent(ctx context.Context, git core.GitRunner, root, slug, message string, stderr io.Writer) error {
	gitDir, err := git.Run(ctx, root, "rev-parse", "--absolute-git-dir")
	if err == nil && gitDir != "" {
		row := map[string]any{
			"ts":      time.Now().Unix(),
			"slug":    slug,
			"message": message,
		}
		if data, merr := json.Marshal(row); merr == nil {
			logPath := filepath.Join(gitDir, fmt.Sprintf("yah-%s-events.jsonl", slug))
			if fh, ferr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); ferr == nil {
				_, _ = fh.Write(append(data, '\n'))
				_ = fh.Close()
			}
		}
	}
	if stderr != nil {
		fmt.Fprintln(stderr, message)
	}
	return nil
}

// openSystemBrowser opens url in the OS default browser unless YAH_NO_OPEN=1.
func openSystemBrowser(url string) (bool, string, string) {
	if os.Getenv("YAH_NO_OPEN") == "1" {
		return false, "", ""
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		if p, err := exec.LookPath("xdg-open"); err == nil {
			cmd = exec.Command(p, url)
		}
	}
	if cmd == nil {
		return false, "", "нет системной команды открытия браузера; открой URL вручную"
	}
	if err := cmd.Start(); err != nil {
		return false, "", err.Error()
	}
	return true, "", ""
}

// cliSessionStore persists role session IDs in <git-dir>/yah-cli-sessions.json
// so OpenCode / Codex / Claude CLI runtimes can natively resume sessions per (runtime, role, slug).
func cliSessionPath(ctx context.Context, git core.GitRunner, root string) string {
	gitDir, err := git.Run(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil || gitDir == "" {
		return ""
	}
	return filepath.Join(gitDir, "yah-cli-sessions.json")
}

func validCLISessionID(sid string) bool {
	if sid == "" || !core.ValidFlagValue(sid) {
		return false
	}
	for _, r := range sid {
		if unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func loadCLISession(ctx context.Context, git core.GitRunner, root, key string) string {
	p := cliSessionPath(ctx, git, root)
	if p == "" || key == "" {
		return ""
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	var m map[string]string
	if json.Unmarshal(data, &m) != nil {
		return ""
	}
	sid := m[key]
	if !validCLISessionID(sid) {
		return ""
	}
	return sid
}

func saveCLISession(ctx context.Context, git core.GitRunner, root, key, sessionID string) {
	p := cliSessionPath(ctx, git, root)
	if p == "" || key == "" {
		return
	}
	if sessionID != "" && !validCLISessionID(sessionID) {
		return
	}
	m := map[string]string{}
	if data, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(data, &m)
	}
	if sessionID == "" {
		delete(m, key)
	} else {
		m[key] = sessionID
	}
	encoded, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	_ = core.WriteFileAtomic(p, encoded, 0o600)
}

// writePromptArtifact saves a role's full assembled prompt under <git-dir>/yah-<slug>-<role>-r<N>-prompt.md
// without overwriting previous rounds.
func writePromptArtifact(ctx context.Context, git core.GitRunner, root, slug, roleName, prompt string) (string, error) {
	gitDir, err := git.Run(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	prefix := fmt.Sprintf("yah-%s-%s-r", slug, roleName)
	const suffix = "-prompt.md"
	maxRound := 0
	if entries, err := os.ReadDir(gitDir); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
				continue
			}
			numStr := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
			if n, err := strconv.Atoi(numStr); err == nil && n > maxRound {
				maxRound = n
			}
		}
	}
	path := filepath.Join(gitDir, fmt.Sprintf("%s%d%s", prefix, maxRound+1, suffix))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, writeErr := io.WriteString(file, prompt)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// CommandExecFunc runs an external agent CLI subprocess (injectable in tests).
type CommandExecFunc func(ctx context.Context, dir, bin string, args []string, stdin string) (stdout, stderr string, err error)

func defaultCommandExec(ctx context.Context, dir, bin string, args []string, stdin string) (string, string, error) {
	return execWithTimeouts(ctx, dir, bin, args, stdin, 0, 0)
}

type syncBuffer struct {
	mu           sync.Mutex
	buf          bytes.Buffer
	lastActivity *atomic.Int64
}

func (w *syncBuffer) Write(p []byte) (int, error) {
	if len(p) > 0 && w.lastActivity != nil {
		w.lastActivity.Store(time.Now().UnixNano())
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *syncBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func runAgentCommand(
	ctx context.Context,
	customExec CommandExecFunc,
	dir, bin string,
	args []string,
	stdin string,
	stepTimeout, idleTimeout time.Duration,
) (string, string, error) {
	if customExec != nil {
		runCtx := ctx
		var cancel context.CancelFunc
		if stepTimeout > 0 {
			runCtx, cancel = context.WithTimeout(ctx, stepTimeout)
			defer cancel()
		}
		out, errOut, err := customExec(runCtx, dir, bin, args, stdin)
		if err != nil && stepTimeout > 0 && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return out, errOut, core.ErrStepTimeout
		}
		return out, errOut, err
	}
	return execWithTimeouts(ctx, dir, bin, args, stdin, stepTimeout, idleTimeout)
}

func execWithTimeouts(
	ctx context.Context,
	dir, bin string,
	args []string,
	stdin string,
	stepTimeout, idleTimeout time.Duration,
) (string, string, error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	setProcessGroup(cmd)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	outBuf := &syncBuffer{lastActivity: &lastActivity}
	errBuf := &syncBuffer{lastActivity: &lastActivity}
	cmd.Stdout = io.Writer(outBuf)
	cmd.Stderr = io.Writer(errBuf)

	if err := cmd.Start(); err != nil {
		return "", "", err
	}

	doneCh := make(chan error, 1)
	go func() {
		doneCh <- cmd.Wait()
	}()

	var stepCh <-chan time.Time
	var stepTimer *time.Timer
	if stepTimeout > 0 {
		stepTimer = time.NewTimer(stepTimeout)
		defer stepTimer.Stop()
		stepCh = stepTimer.C
	}

	var idleCh <-chan time.Time
	var idleTicker *time.Ticker
	if idleTimeout > 0 {
		interval := idleTimeout / 4
		if interval > time.Second {
			interval = time.Second
		}
		if interval < 10*time.Millisecond {
			interval = 10 * time.Millisecond
		}
		idleTicker = time.NewTicker(interval)
		defer idleTicker.Stop()
		idleCh = idleTicker.C
	}

	waitAfterKill := func() {
		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
		}
	}

	for {
		select {
		case err := <-doneCh:
			return outBuf.String(), errBuf.String(), err
		case <-ctx.Done():
			killProcessGroup(cmd)
			waitAfterKill()
			return outBuf.String(), errBuf.String(), ctx.Err()
		case <-stepCh:
			killProcessGroup(cmd)
			waitAfterKill()
			return outBuf.String(), errBuf.String(), core.ErrStepTimeout
		case <-idleCh:
			last := time.Unix(0, lastActivity.Load())
			if time.Since(last) >= idleTimeout {
				killProcessGroup(cmd)
				waitAfterKill()
				return outBuf.String(), errBuf.String(), core.ErrIdleTimeout
			}
		}
	}
}

// extractJSONSessionID scans single JSON object or JSONL lines for a session/thread ID.
func extractJSONSessionID(raw string) string {
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) != nil {
			continue
		}
		for _, k := range []string{"session_id", "sessionID", "sessionId", "thread_id", "threadId"} {
			if s, _ := obj[k].(string); validCLISessionID(s) {
				return s
			}
		}
		if part, ok := obj["part"].(map[string]any); ok {
			if s, _ := part["sessionID"].(string); validCLISessionID(s) {
				return s
			}
		}
	}
	return ""
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}
