package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"yah/internal/core"
)

// ProjectGatesPlugin runs deterministic routine_checks in parallel across RepoScope
// targets AND bridges language-agnostic external shell hooks from .yah.json
// onto the typed HookBus.
type ProjectGatesPlugin struct{}

func NewProjectGatesPlugin() *ProjectGatesPlugin { return &ProjectGatesPlugin{} }
func (p *ProjectGatesPlugin) Name() string       { return "projectgates" }

func (p *ProjectGatesPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnValidateDone(30, p.runRoutineChecks)
	ctx.Hooks.OnValidateDone(32, p.runCodeSlopGate)
	ctx.Hooks.OnPromptDynamic(47, p.injectRoutineChecksPassed)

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
		ran, err := CheckProjectGateWithCount(ctx, hctx.Root, nil, 120)
		if ev.State != nil {
			ev.State.RoutineChecksConfigured = ran > 0
			if err == nil && ran > 0 {
				endSHA := ev.EndSHA
				if endSHA == "" {
					endSHA = ev.State.End
				}
				ev.State.RoutineChecksPassedEnd = endSHA
			} else {
				ev.State.RoutineChecksPassedEnd = ""
			}
		}
		return err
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
	counts := make([]int, len(childTargets)+1)
	var wg sync.WaitGroup
	for i, t := range childTargets {
		wg.Add(1)
		go func(idx int, target core.RepoTarget) {
			defer wg.Done()
			timeout := target.FallbackTimeout
			if timeout <= 0 {
				timeout = 120
			}
			ran, err := CheckProjectGateWithCount(ctx, target.Path, target.FallbackChecks, timeout)
			counts[idx] = ran
			if err != nil {
				errs[idx] = fmt.Errorf("[%s] %w", target.Name, err)
			}
		}(i, t)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		counts[len(childTargets)], errs[len(childTargets)] = CheckProjectGateWithCount(ctx, hctx.Root, nil, 120)
	}()
	wg.Wait()

	totalRan := 0
	for _, c := range counts {
		totalRan += c
	}
	for _, err := range errs {
		if err != nil {
			if ev.State != nil {
				ev.State.RoutineChecksConfigured = totalRan > 0
				ev.State.RoutineChecksPassedEnd = ""
			}
			return err
		}
	}
	if ev.State != nil {
		ev.State.RoutineChecksConfigured = totalRan > 0
		if totalRan > 0 {
			endSHA := ev.EndSHA
			if endSHA == "" {
				endSHA = ev.State.End
			}
			ev.State.RoutineChecksPassedEnd = endSHA
		} else {
			ev.State.RoutineChecksPassedEnd = ""
		}
	}
	return nil
}

func (p *ProjectGatesPlugin) injectRoutineChecksPassed(_ context.Context, _ *core.Context, ev *core.PromptEvent) error {
	if ev == nil || ev.State == nil || strings.ToLower(ev.Role) != "reviewer" {
		return nil
	}
	if ev.State.RoutineChecksPassedEnd == "" || ev.State.RoutineChecksPassedEnd != ev.State.End {
		return nil
	}
	ev.AddDynamic("routine-checks-passed", 47,
		fmt.Sprintf("`routine_checks` уже пройдены движком YAH на текущем SHA (%s) — не трать время на их повторный запуск.", ev.State.RoutineChecksPassedEnd))
	return nil
}

// CheckProjectGate runs deterministic routine_checks configured in .yah.json (or fallbackChecks).
func CheckProjectGate(ctx context.Context, root string, fallbackChecks []string, fallbackTimeout int) error {
	_, err := CheckProjectGateWithCount(ctx, root, fallbackChecks, fallbackTimeout)
	return err
}

// CheckProjectGateWithCount runs deterministic routine_checks and returns the number of executed commands.
func CheckProjectGateWithCount(ctx context.Context, root string, fallbackChecks []string, fallbackTimeout int) (int, error) {
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return 0, err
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
	ran := 0
	for _, rawCmd := range commands {
		cmdStr := strings.TrimSpace(rawCmd)
		if cmdStr == "" {
			continue
		}
		ran++
		runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
		combined, err := runShellInProcessGroup(runCtx, root, cmdStr, nil, false)
		cancel()
		if err != nil {
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				return ran, fmt.Errorf("Гейт проекта: таймаут (%ds) на команде `%s`.", timeout, cmdStr)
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
			return ran, fmt.Errorf("Гейт проекта не прошёл (`%s`, код %d).%s", cmdStr, code, detail)
		}
		if reason, zero := detectZeroTestsRan(combined); zero {
			return ran, fmt.Errorf("Гейт проекта не прошёл (`%s`: выполнено 0 тестов — %s).", cmdStr, reason)
		}
	}
	return ran, nil
}

var (
	ansiEscapeRe       = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	goTestOkPkgRe      = regexp.MustCompile(`^ok\s+\S+`)
	goTestNoTestFileRe = regexp.MustCompile(`^\?\s+\S+\s+\[no test files\]`)
	cargoResultRe      = regexp.MustCompile(`(?i)test result:\s*ok\.\s*(\d+)\s+passed\b`)
	positivePassedRe   = regexp.MustCompile(`(?i)\b[1-9]\d*\s+passed\b`)
	pytestZeroRe       = regexp.MustCompile(`(?i)(?:collected 0 items|no tests ran in\s+)`)
	jestVitestZeroRe   = regexp.MustCompile(`(?i)(?:no tests found|no test files found|tests:\s+0 total\b|test files\s+0\b)`)
)

func detectZeroTestsRan(raw string) (string, bool) {
	cleaned := ansiEscapeRe.ReplaceAllString(raw, "")
	cleaned = strings.ReplaceAll(cleaned, "\r\n", "\n")

	// 1. Go test: at least one zero-run line and zero real passed packages/tests.
	hasGoZero := false
	hasGoPass := false
	for _, line := range strings.Split(cleaned, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.Contains(trimmed, "[no tests to run]") ||
			goTestNoTestFileRe.MatchString(trimmed) ||
			strings.Contains(trimmed, "testing: warning: no tests to run") {
			hasGoZero = true
			continue
		}
		if goTestOkPkgRe.MatchString(trimmed) || strings.HasPrefix(trimmed, "--- PASS:") {
			hasGoPass = true
		}
	}
	if hasGoZero && !hasGoPass {
		return "go test: [no tests to run] / [no test files]", true
	}

	// 2. Cargo test: at least one `test result: ok. N passed` line and sum of passed == 0.
	cargoMatches := cargoResultRe.FindAllStringSubmatch(cleaned, -1)
	if len(cargoMatches) > 0 {
		totalPassed := 0
		for _, m := range cargoMatches {
			n, _ := strconv.Atoi(m[1])
			totalPassed += n
		}
		if totalPassed == 0 {
			return "cargo test: 0 passed", true
		}
	}

	// 3. Pytest: collected 0 items / no tests ran and no positive passed count.
	if pytestZeroRe.MatchString(cleaned) && !positivePassedRe.MatchString(cleaned) {
		return "pytest: collected 0 items / no tests ran", true
	}

	// 4. Jest / Vitest: No tests found / 0 total / Test Files 0 and no positive passed count.
	if jestVitestZeroRe.MatchString(cleaned) && !positivePassedRe.MatchString(cleaned) {
		return "jest/vitest: 0 tests ran", true
	}

	return "", false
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
	cmd := shellCommand(cmdStr)
	cmd.Dir = dir
	configureProcGroup(cmd)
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
		killProcGroup(cmd)
		<-done
		return combined.String(), ctx.Err()
	}
}

func runShellSplitInProcessGroup(ctx context.Context, dir, cmdStr string, stdin []byte) (string, string, error) {
	cmd := shellCommand(cmdStr)
	cmd.Dir = dir
	configureProcGroup(cmd)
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
		killProcGroup(cmd)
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
