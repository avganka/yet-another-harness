package guardrails

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

const ManagedHookMarker = "# orca-git-guardrail"

// PreCommitHook returns a pure-bash (~5ms) pre-commit hook that blocks:
// 1. Direct commits to protected branches (main, master, default_branch) unless ORCA_ALLOW_MAIN_COMMIT=1.
// 2. Commits during active "reviewing" stage in .git/orca-*.json unless ORCA_ALLOW_REVIEW_COMMIT=1.
func PreCommitHook(protectedBranches []string) string {
	seen := map[string]bool{}
	var branches []string
	for _, b := range append([]string{"main", "master"}, protectedBranches...) {
		b = strings.TrimSpace(b)
		if b != "" && !seen[b] {
			seen[b] = true
			branches = append(branches, b)
		}
	}
	checks := make([]string, len(branches))
	for i, b := range branches {
		checks[i] = fmt.Sprintf(`[[ "$branch" == %q ]]`, b)
	}
	return fmt.Sprintf(`#!/usr/bin/env bash
%s
set -euo pipefail
if [[ "${ORCA_ALLOW_MAIN_COMMIT:-0}" != "1" ]]; then
    branch=$(git symbolic-ref --short HEAD 2>/dev/null || true)
    if %s; then
        echo "Orca guardrail: прямые коммиты в $branch заблокированы. Используй ветку фичи или ORCA_ALLOW_MAIN_COMMIT=1." >&2
        exit 1
    fi
fi
if [[ "${ORCA_ALLOW_REVIEW_COMMIT:-0}" != "1" ]]; then
    git_dir=$(git rev-parse --git-dir 2>/dev/null || true)
    if [[ -n "$git_dir" ]]; then
        shopt -s nullglob
        for st in "$git_dir"/orca-*.json; do
            if grep -qE '"stage"[[:space:]]*:[[:space:]]*"reviewing"' "$st" 2>/dev/null; then
                echo "Orca guardrail: коммиты заблокированы на этапе reviewing ($st). Сначала заверши ревью через FLOW done или задай ORCA_ALLOW_REVIEW_COMMIT=1." >&2
                exit 1
            fi
        done
        shopt -u nullglob
    fi
fi
`, ManagedHookMarker, strings.Join(checks, " || "))
}

// PrePushHook blocks accidental git push unless ORCA_ALLOW_PUSH=1.
const PrePushHook = `#!/usr/bin/env bash
` + ManagedHookMarker + `
set -euo pipefail
if [[ "${ORCA_ALLOW_PUSH:-0}" == "1" ]]; then
    exit 0
fi
echo "Orca guardrail: git push заблокирован. Для явного пуша пользователем задай ORCA_ALLOW_PUSH=1." >&2
exit 1
`

// Install installs non-destructive pre-commit and pre-push guardrail hooks in .git/hooks.
func Install(ctx context.Context, git core.GitRunner, root string, protectedBranches []string) (map[string]string, error) {
	commonDir, err := core.GitCommonDir(ctx, git, root)
	if err != nil {
		return nil, err
	}
	hooksDir := filepath.Join(commonDir, "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return nil, err
	}
	hooks := map[string]string{
		"pre-commit": PreCommitHook(protectedBranches),
		"pre-push":   PrePushHook,
	}
	results := make(map[string]string, 2)
	for name, body := range hooks {
		hookPath := filepath.Join(hooksDir, name)
		if existing, err := os.ReadFile(hookPath); err == nil {
			if !strings.Contains(string(existing), ManagedHookMarker) {
				results[name] = "skipped (custom hook exists)"
				continue
			}
		}
		if err := os.WriteFile(hookPath, []byte(body), 0o755); err != nil {
			return nil, err
		}
		if err := os.Chmod(hookPath, 0o755); err != nil {
			return nil, err
		}
		results[name] = "installed"
	}
	return results, nil
}

// Uninstall removes only Orca-managed pre-commit/pre-push hooks, preserving custom hooks.
func Uninstall(ctx context.Context, git core.GitRunner, root string) (map[string]string, error) {
	commonDir, err := core.GitCommonDir(ctx, git, root)
	if err != nil {
		return nil, err
	}
	hooksDir := filepath.Join(commonDir, "hooks")
	results := make(map[string]string, 2)
	for _, name := range []string{"pre-commit", "pre-push"} {
		hookPath := filepath.Join(hooksDir, name)
		existing, err := os.ReadFile(hookPath)
		if err != nil {
			if os.IsNotExist(err) {
				results[name] = "absent"
				continue
			}
			return nil, err
		}
		if !strings.Contains(string(existing), ManagedHookMarker) {
			results[name] = "skipped (custom hook)"
			continue
		}
		if err := os.Remove(hookPath); err != nil {
			return nil, err
		}
		results[name] = "removed"
	}
	return results, nil
}

// HasManagedHooks reports whether root's git hooks directory contains any Orca-managed hook.
func HasManagedHooks(ctx context.Context, git core.GitRunner, root string) bool {
	commonDir, err := core.GitCommonDir(ctx, git, root)
	if err != nil {
		return false
	}
	for _, name := range []string{"pre-commit", "pre-push"} {
		data, err := os.ReadFile(filepath.Join(commonDir, "hooks", name))
		if err == nil && strings.Contains(string(data), ManagedHookMarker) {
			return true
		}
	}
	return false
}
