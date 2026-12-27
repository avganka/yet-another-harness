package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

// ProjectGatesPlugin runs deterministic routine_checks in parallel across RepoScope
// targets AND bridges language-agnostic external shell hooks from .orca-gates.json
// onto the typed HookBus.
type ProjectGatesPlugin struct{}

func NewProjectGatesPlugin() *ProjectGatesPlugin { return &ProjectGatesPlugin{} }
func (p *ProjectGatesPlugin) Name() string       { return "projectgates" }

func (p *ProjectGatesPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnValidateDone(30, p.runRoutineChecks)

	// Wire external project shell hooks onto every lifecycle hook point.
	ctx.Hooks.OnBeforeTransition(80, func(c context.Context, h *core.Context, ev *core.TransitionEvent) error {
		return runExternalTransitionHooks(c, h, "before_transition", ev)
	})
	ctx.Hooks.OnValidateDone(80, func(c context.Context, h *core.Context, ev *core.TransitionEvent) error {
		return runExternalTransitionHooks(c, h, "validate_done", ev)
	})
	ctx.Hooks.OnAfterTransition(80, func(c context.Context, h *core.Context, ev *core.TransitionEvent) error {
		return runExternalTransitionHooks(c, h, "after_transition", ev)
	})
	ctx.Hooks.OnPrepareDispatch(80, func(c context.Context, h *core.Context, ev *core.TransitionEvent) error {
		return runExternalTransitionHooks(c, h, "prepare_dispatch", ev)
	})
	ctx.Hooks.OnPromptDynamic(80, func(c context.Context, h *core.Context, ev *core.PromptEvent) error {
		return runExternalPromptHooks(c, h, "prompt_dynamic", ev)
	})
	ctx.Hooks.OnBeforeFinish(80, func(c context.Context, h *core.Context, ev *core.FinishEvent) error {
		return runExternalFinishHooks(c, h, "before_finish", ev)
	})
	ctx.Hooks.OnAfterFinish(80, func(c context.Context, h *core.Context, ev *core.FinishEvent) error {
		return runExternalFinishHooks(c, h, "after_finish", ev)
	})
	ctx.Hooks.OnAfterCleanup(80, func(c context.Context, h *core.Context, ev *core.FinishEvent) error {
		return runExternalFinishHooks(c, h, "after_cleanup", ev)
	})
	return nil
}

func (p *ProjectGatesPlugin) runRoutineChecks(ctx context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if ev.FromStage == "reviewing" {
		return nil
	}
	if !hctx.Scope.IsWorkspace() {
		return CheckProjectGate(ctx, hctx.Root, nil, 120)
	}
	targets := hctx.Scope.Targets(ev.State, ev.EndMap, ev.BaseSHA, ev.EndSHA)
	var childTargets []core.RepoTarget
	for _, t := range targets {
		if !t.IsWorkspaceRoot {
			childTargets = append(childTargets, t)
		}
	}

	// Run all affected child repo gates + root workspace gate in parallel.
	errs := make([]error, len(childTargets)+1)
	var wg sync.WaitGroup
	for i, t := range childTargets {
		wg.Add(1)
		go func(idx int, target core.RepoTarget) {
			defer wg.Done()
			timeout := target.FallbackTimeout
			if timeout <= 0 {
				timeout = 120
			}
			if err := CheckProjectGate(ctx, target.Path, target.FallbackChecks, timeout); err != nil {
				errs[idx] = fmt.Errorf("[%s] %w", target.Name, err)
			}
		}(i, t)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[len(childTargets)] = CheckProjectGate(ctx, hctx.Root, nil, 120)
	}()
	wg.Wait()

	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// CheckProjectGate runs deterministic routine_checks configured in .orca-gates.json (or fallbackChecks).
func CheckProjectGate(ctx context.Context, root string, fallbackChecks []string, fallbackTimeout int) error {
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return err
	}
	commands := fallbackChecks
	if cfg.HasRoutineChecks {
		commands = cfg.RoutineChecks
	}
	timeout := fallbackTimeout
	if timeout <= 0 {
		timeout = 120
	}
	if cfg.HasTimeoutSeconds && cfg.TimeoutSeconds > 0 {
		timeout = cfg.TimeoutSeconds
	}
	for _, rawCmd := range commands {
		cmdStr := strings.TrimSpace(rawCmd)
		if cmdStr == "" {
			continue
		}
		runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
		combined, err := runShellInProcessGroup(runCtx, root, cmdStr, nil, false)
		cancel()
		if err != nil {
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("Гейт проекта: таймаут (%ds) на команде `%s`.", timeout, cmdStr)
			}
			code := 1
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			}
			tail := lastLines(combined, 8)
			detail := ""
			if tail != "" {
				detail = "\n" + tail
			}
			return fmt.Errorf("Гейт проекта не прошёл (`%s`, код %d).%s", cmdStr, code, detail)
		}
	}
	return nil
}

type hookOutput struct {
	Warnings     []string `json:"warnings"`
	PromptAppend string   `json:"prompt_append"`
}

func hookMatches(matcher string, candidates ...string) bool {
	m := strings.TrimSpace(matcher)
	if m == "" {
		return true
	}
	rx, err := regexp.Compile(m)
	if err != nil {
		return false
	}
	for _, c := range candidates {
		if c != "" && rx.MatchString(c) {
			return true
		}
	}
	return false
}

func runShellHook(ctx context.Context, root string, hook core.ShellHookConfig, payload map[string]any) (hookOutput, string, error) {
	cmdStr := strings.TrimSpace(hook.Command)
	if cmdStr == "" {
		return hookOutput{}, "", nil
	}
	timeout := hook.Timeout
	if timeout <= 0 {
		timeout = 60
	}
	inputJSON, err := json.Marshal(payload)
	if err != nil {
		return hookOutput{}, "", err
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	stdoutStr, stderrStr, err := runShellSplitInProcessGroup(runCtx, root, cmdStr, inputJSON)
	if err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return hookOutput{}, "", fmt.Errorf("Проектный хук `%s`: таймаут (%ds).", cmdStr, timeout)
		}
		tail := lastLines(strings.TrimSpace(stderrStr), 8)
		if tail == "" {
			tail = lastLines(strings.TrimSpace(stdoutStr), 8)
		}
		detail := ""
		if tail != "" {
			detail = "\n" + tail
		}
		return hookOutput{}, detail, fmt.Errorf("Проектный хук `%s` завершился с ошибкой.%s", cmdStr, detail)
	}

	var parsed hookOutput
	outTrimmed := strings.TrimSpace(stdoutStr)
	if strings.HasPrefix(outTrimmed, "{") && strings.HasSuffix(outTrimmed, "}") {
		_ = json.Unmarshal([]byte(outTrimmed), &parsed)
	}
	return parsed, "", nil
}

func runShellInProcessGroup(ctx context.Context, dir, cmdStr string, stdin []byte, _ bool) (string, error) {
	cmd := exec.Command("sh", "-c", cmdStr)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return combined.String(), err
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-done
		return combined.String(), ctx.Err()
	}
}

func runShellSplitInProcessGroup(ctx context.Context, dir, cmdStr string, stdin []byte) (string, string, error) {
	cmd := exec.Command("sh", "-c", cmdStr)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		return "", "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return stdoutBuf.String(), stderrBuf.String(), err
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-done
		return stdoutBuf.String(), stderrBuf.String(), ctx.Err()
	}
}

func runExternalTransitionHooks(ctx context.Context, hctx *core.Context, eventName string, ev *core.TransitionEvent) error {
	hooks := hctx.Config.Hooks[eventName]
	if len(hooks) == 0 {
		return nil
	}
	role := ev.Role
	if role == "" {
		if ev.FromStage == "reviewing" {
			role = "reviewer"
		} else {
			role = "builder"
		}
	}
	targets := hctx.Scope.Targets(ev.State, ev.EndMap, ev.BaseSHA, ev.EndSHA)
	repoRows := make([]map[string]any, 0, len(targets))
	for _, t := range targets {
		repoRows = append(repoRows, map[string]any{
			"name":           t.Name,
			"path":           t.Path,
			"base":           t.BaseSHA,
			"end":            t.EndSHA,
			"default_branch": t.DefaultBranch,
		})
	}
	fixes := 0
	if ev.State != nil {
		fixes = ev.State.Fixes
	}
	payload := map[string]any{
		"event":      eventName,
		"slug":       ev.Slug,
		"action":     ev.Action,
		"stage":      ev.FromStage,
		"next_stage": ev.NextStage,
		"role":       role,
		"root":       hctx.Root,
		"repos":      repoRows,
		"base_sha":   ev.BaseSHA,
		"end_sha":    ev.EndSHA,
		"fixes":      fixes,
		"verdict":    ev.Verdict,
	}

	for _, hook := range hooks {
		if !hookMatches(hook.Matcher, role, ev.FromStage, ev.NextStage, ev.Action, eventName, role+":"+ev.FromStage) {
			continue
		}
		out, _, err := runShellHook(ctx, hctx.Root, hook, payload)
		if err != nil {
			if strings.EqualFold(strings.TrimSpace(hook.OnError), "warn") {
				ev.Warnings = append(ev.Warnings, err.Error())
				if hctx.Stderr != nil {
					fmt.Fprintf(hctx.Stderr, "[hook warn] %s\n", err.Error())
				}
				continue
			}
			return err
		}
		if len(out.Warnings) > 0 {
			ev.Warnings = append(ev.Warnings, out.Warnings...)
		}
		if strings.TrimSpace(out.PromptAppend) != "" {
			ev.PromptAppends = append(ev.PromptAppends, strings.TrimSpace(out.PromptAppend))
		}
	}
	return nil
}

func runExternalPromptHooks(ctx context.Context, hctx *core.Context, eventName string, ev *core.PromptEvent) error {
	hooks := hctx.Config.Hooks[eventName]
	if len(hooks) == 0 {
		return nil
	}
	payload := map[string]any{
		"event":       eventName,
		"slug":        ev.Slug,
		"role":        ev.Role,
		"branch":      ev.Branch,
		"root":        ev.Root,
		"quick":       ev.Quick,
		"no_worktree": ev.NoWorktree,
		"fallback":    ev.Fallback,
		"fresh":       ev.Fresh,
	}
	for i, hook := range hooks {
		if !hookMatches(hook.Matcher, ev.Role, eventName) {
			continue
		}
		out, _, err := runShellHook(ctx, hctx.Root, hook, payload)
		if err != nil {
			if strings.EqualFold(strings.TrimSpace(hook.OnError), "warn") {
				if hctx.Stderr != nil {
					fmt.Fprintf(hctx.Stderr, "[hook warn] %s\n", err.Error())
				}
				continue
			}
			return err
		}
		if strings.TrimSpace(out.PromptAppend) != "" {
			ev.AddDynamic(fmt.Sprintf("external-hook-%d", i), 85+i, strings.TrimSpace(out.PromptAppend))
		}
	}
	return nil
}

func runExternalFinishHooks(ctx context.Context, hctx *core.Context, eventName string, ev *core.FinishEvent) error {
	hooks := hctx.Config.Hooks[eventName]
	if len(hooks) == 0 {
		return nil
	}
	payload := map[string]any{
		"event":  eventName,
		"slug":   ev.Slug,
		"action": ev.Action,
		"root":   hctx.Root,
		"result": ev.Result,
	}
	for _, hook := range hooks {
		if !hookMatches(hook.Matcher, ev.Action, eventName) {
			continue
		}
		_, _, err := runShellHook(ctx, hctx.Root, hook, payload)
		if err != nil {
			if strings.EqualFold(strings.TrimSpace(hook.OnError), "warn") {
				if hctx.Stderr != nil {
					fmt.Fprintf(hctx.Stderr, "[hook warn] %s\n", err.Error())
				}
				continue
			}
			return err
		}
	}
	return nil
}

func lastLines(s string, maxLines int) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	if len(lines) <= maxLines {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[len(lines)-maxLines:], "\n")
}
