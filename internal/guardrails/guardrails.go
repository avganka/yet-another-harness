package guardrails

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"yah/internal/core"
)

const ManagedHookMarker = "# yah-git-guardrail"

var LegacyManagedHookMarkers = []string{
	"# orca-git-guardrail",
	"# agent-flow-git-guardrail",
}

func isLegacyManagedHook(content string) bool {
	if strings.Contains(content, ManagedHookMarker) {
		return false
	}
	for _, marker := range LegacyManagedHookMarkers {
		if strings.Contains(content, marker) {
			return true
		}
	}
	return false
}

func isAnyManagedHook(content string) bool {
	return strings.Contains(content, ManagedHookMarker) || isLegacyManagedHook(content)
}

func normalizeProtectedBranches(protectedBranches []string) []string {
	seen := map[string]bool{}
	var branches []string
	for _, b := range append([]string{"main", "master"}, protectedBranches...) {
		b = strings.TrimSpace(b)
		if b != "" && !seen[b] {
			seen[b] = true
			branches = append(branches, b)
		}
	}
	return branches
}

// bashGlobExpr safely turns a branch name or glob (e.g. "release/*") into a bash
// pattern expression where literal parts are single-quoted and '*' / '?' stay wildcards.
func bashGlobExpr(pattern string) string {
	var b strings.Builder
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			b.WriteString(core.ShellQuote(lit.String()))
			lit.Reset()
		}
	}
	for i := 0; i < len(pattern); i++ {
		ch := pattern[i]
		if ch == '*' || ch == '?' {
			flush()
			b.WriteByte(ch)
		} else {
			lit.WriteByte(ch)
		}
	}
	flush()
	if b.Len() == 0 {
		return "''"
	}
	return b.String()
}

// PreCommitHook returns a pure-bash (~5ms, 0 external forks on fast path) pre-commit hook that blocks:
// 1. Direct commits to protected branches (main, master, default_branch, globs) unless YAH_ALLOW_MAIN_COMMIT=1.
// 2. Commits during active "reviewing" stage in .git/yah-*.json unless YAH_ALLOW_REVIEW_COMMIT=1.
func PreCommitHook(protectedBranches []string) string {
	return commitHook(normalizeProtectedBranches(protectedBranches))
}
func commitHook(branches []string) string {
	if len(branches) == 0 {
		branches = []string{"refs/heads/.invalid"}
	}
	checks := make([]string, len(branches))
	for i, b := range branches {
		checks[i] = fmt.Sprintf(`[[ "$branch" == %s ]]`, bashGlobExpr(b))
	}
	return fmt.Sprintf(`#!/usr/bin/env bash
%s
set -euo pipefail

RESOLVED_GD=""
resolve_git_dir() {
    RESOLVED_GD=""
    local base="$1"
    if [[ -d "$base/.git" ]]; then
        RESOLVED_GD="$base/.git"
    elif [[ -f "$base/.git" ]]; then
        local line=""
        IFS= read -r line < "$base/.git" || true
        if [[ "$line" == "gitdir: "* ]]; then
            local p="${line#gitdir: }"
            if [[ "$p" == /* ]]; then
                RESOLVED_GD="$p"
            else
                RESOLVED_GD="$base/$p"
            fi
        fi
    fi
}

git_dir="${GIT_DIR:-}"
top_dir="${GIT_WORK_TREE:-$PWD}"
if [[ -z "$git_dir" ]]; then
    resolve_git_dir "$PWD"
    if [[ -n "$RESOLVED_GD" ]]; then
        git_dir="$RESOLVED_GD"
        top_dir="$PWD"
    else
        rev_out=$(git rev-parse --git-dir --show-toplevel 2>/dev/null || true)
        git_dir="${rev_out%%$'\n'*}"
        top_dir="${rev_out#*$'\n'}"
        [[ "$top_dir" != "$rev_out" ]] || top_dir="$PWD"
    fi
fi

if [[ "${YAH_ALLOW_MAIN_COMMIT:-0}" != "1" ]]; then
    branch=""
    if [[ -n "$git_dir" && -f "$git_dir/HEAD" ]]; then
        head_line=""
        IFS= read -r head_line < "$git_dir/HEAD" || true
        if [[ "$head_line" == "ref: refs/heads/.invalid" ]]; then
            branch=$(git symbolic-ref --short HEAD 2>/dev/null || true)
        elif [[ "$head_line" == "ref: refs/heads/"* ]]; then
            branch="${head_line#ref: refs/heads/}"
        fi
    else
        branch=$(git symbolic-ref --short HEAD 2>/dev/null || true)
    fi
    if %s; then
        echo "yah guardrail: прямые коммиты в $branch заблокированы. Используй ветку фичи или YAH_ALLOW_MAIN_COMMIT=1." >&2
        exit 1
    fi
fi

if [[ "${YAH_ALLOW_REVIEW_COMMIT:-0}" != "1" ]]; then
    review_re='"stage"[[:space:]]*:[[:space:]]*"reviewing"'
    check_review_dir() {
        local gd="$1"
        [[ -n "$gd" && -d "$gd" ]] || return 0
        local st content
        shopt -s nullglob
        for st in "$gd"/yah-*.json; do
            [[ -r "$st" ]] || continue
            content=""
            IFS= read -r -d '' content < "$st" || true
            if [[ "$content" =~ $review_re ]]; then
                echo "yah guardrail: коммиты заблокированы на этапе reviewing ($st). Сначала заверши ревью через FLOW done или задай YAH_ALLOW_REVIEW_COMMIT=1." >&2
                exit 1
            fi
        done
        shopt -u nullglob
    }
    check_review_dir "$git_dir"
    if [[ -n "$top_dir" && -f "$top_dir/../../workspace.json" ]]; then
        resolve_git_dir "$top_dir/../.."
        if [[ -n "$RESOLVED_GD" ]]; then
            check_review_dir "$RESOLVED_GD"
        fi
    fi
fi

if [[ "${YAH_ALLOW_PARTIAL_STAGE:-0}" != "1" ]]; then
    partial_files=()
    while IFS= read -r -d '' entry; do
        [[ ${#entry} -ge 4 ]] || continue
        x="${entry:0:1}"
        y="${entry:1:1}"
        p="${entry:3}"
        if [[ "$x" =~ [MARC] && "$y" =~ [MD] ]]; then
            partial_files+=("$p")
        fi
        if [[ "$x" == "R" || "$x" == "C" ]]; then
            IFS= read -r -d '' _ || true
        fi
    done < <(git status --porcelain -uno -z 2>/dev/null || true)
    if [[ ${#partial_files[@]} -gt 0 ]]; then
        echo "yah guardrail: обнаружены частично проиндексированные файлы (одновременные staged и unstaged правки):" >&2
        for pf in "${partial_files[@]}"; do
            echo "  - $pf" >&2
        done
        echo "Зафиксируй изменения целиком (git add / git commit -a) или задай YAH_ALLOW_PARTIAL_STAGE=1." >&2
        exit 1
    fi
fi

if [[ "${YAH_ALLOW_GITLINK:-0}" != "1" ]]; then
    bad_gitlinks=()
    sub_paths=$'\n'
    if [[ -f "$top_dir/.gitmodules" ]]; then
        while IFS= read -r -d '' cfg_entry; do
            sub_p="${cfg_entry#*$'\n'}"
            sub_p="${sub_p#./}"
            sub_p="${sub_p%%/}"
            [[ -n "$sub_p" ]] && sub_paths+="$sub_p"$'\n'
        done < <(git config -f "$top_dir/.gitmodules" --get-regexp -z '^submodule\..*\.path$' 2>/dev/null || true)
    fi
    while IFS= read -r -d '' meta; do
        IFS= read -r -d '' gpath || break
        [[ "$meta" == :* ]] || continue
        read -r _oldm newm _olds _news gst <<< "${meta#:}"
        if [[ "$newm" == "160000" && "$gst" != D* ]]; then
            norm_p="${gpath#./}"
            norm_p="${norm_p%%/}"
            if [[ "$sub_paths" != *$'\n'"$norm_p"$'\n'* ]]; then
                bad_gitlinks+=("$gpath")
            fi
        fi
    done < <(git diff --cached --raw --no-renames -z 2>/dev/null || true)
    if [[ ${#bad_gitlinks[@]} -gt 0 ]]; then
        echo "yah guardrail: обнаружен случайный gitlink (mode 160000), не объявленный в .gitmodules:" >&2
        for gl in "${bad_gitlinks[@]}"; do
            echo "  - $gl" >&2
        done
        echo "Удали вложенный .git или объяви субмодуль в .gitmodules; для обхода задай YAH_ALLOW_GITLINK=1." >&2
        exit 1
    fi
fi
`, ManagedHookMarker, strings.Join(checks, " || "))
}

// PrePushHook blocks accidental git push unless YAH_ALLOW_PUSH=1.
const PrePushHook = `#!/usr/bin/env bash
` + ManagedHookMarker + `
set -euo pipefail
if [[ "${YAH_ALLOW_PUSH:-0}" == "1" ]]; then
    exit 0
fi
echo "yah guardrail: git push заблокирован. Для явного пуша пользователем задай YAH_ALLOW_PUSH=1." >&2
exit 1
`

// PrePushHookForPolicy returns a pure-bash pre-push hook enforcing pushPolicy:
// - "deny" (default): blocks all pushes unless YAH_ALLOW_PUSH=1
// - "feature-only": allows pushing feature branches, blocks pushing/deleting protected branches
// - "allow": allows git push
func PrePushHookForPolicy(pushPolicy string, protectedBranches []string) string {
	switch strings.ToLower(strings.TrimSpace(pushPolicy)) {
	case "allow":
		return fmt.Sprintf(`#!/usr/bin/env bash
%s
# push_policy=allow
exit 0
`, ManagedHookMarker)
	case "feature-only":
		branches := normalizeProtectedBranches(protectedBranches)
		checks := make([]string, len(branches))
		for i, b := range branches {
			checks[i] = fmt.Sprintf(`[[ "$branch" == %s ]]`, bashGlobExpr(b))
		}
		return fmt.Sprintf(`#!/usr/bin/env bash
%s
# push_policy=feature-only
set -euo pipefail
if [[ "${YAH_ALLOW_PUSH:-0}" == "1" ]]; then
    exit 0
fi
while IFS=' ' read -r local_ref local_sha remote_ref remote_sha; do
    [[ -n "${remote_ref:-}" ]] || continue
    [[ "$remote_ref" == refs/heads/* ]] || exit 1
    branch="${remote_ref#refs/heads/}"
    if %s; then
        echo "yah guardrail: push в защищённую ветку $branch заблокирован (push_policy=feature-only). Используй ветку фичи или YAH_ALLOW_PUSH=1." >&2
        exit 1
    fi
done
exit 0
`, ManagedHookMarker, strings.Join(checks, " || "))
	default:
		return PrePushHook
	}
}

// Install installs non-destructive pre-commit and pre-push guardrail hooks in .git/hooks
// with default push_policy="deny".
func Install(ctx context.Context, git core.GitRunner, root string, protectedBranches []string) (map[string]string, error) {
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return nil, err
	}
	g := cfg.EffectiveGit()
	g.ProtectedBranches = append(g.ProtectedBranches, protectedBranches...)
	return InstallConfig(ctx, git, root, g)
}

// InstallWithPolicy installs non-destructive pre-commit and pre-push guardrail hooks
// respecting pushPolicy ("deny" | "feature-only" | "allow") and protectedBranches.
func InstallWithPolicy(ctx context.Context, git core.GitRunner, root, pushPolicy string, protectedBranches []string) (map[string]string, error) {
	return installHooks(ctx, git, root, PreCommitHook(protectedBranches), PrePushHookForPolicy(pushPolicy, protectedBranches))
}

func InstallConfig(ctx context.Context, git core.GitRunner, root string, g core.GitConfig) (map[string]string, error) {
	if len(g.Branches) == 0 {
		return InstallWithPolicy(ctx, git, root, g.PushPolicy, g.EffectiveProtectedBranches())
	}
	return installHooks(ctx, git, root, commitHook(g.GuardedBranches()), pushHook(g))
}

func pushHook(g core.GitConfig) string {
	var script strings.Builder
	script.WriteString(`#!/usr/bin/env bash
` + ManagedHookMarker + `
set -euo pipefail
if [[ "${YAH_ALLOW_PUSH:-0}" == 1 ]]; then exit 0; fi
deny() { echo "yah guardrail: push $remote_ref запрещён" >&2; exit 1; }
while IFS=' ' read -r local_ref local_sha remote_ref remote_sha; do
  [[ -n "${remote_ref:-}" ]] || continue
`)
	// Tags (refs/tags/*) respect BranchConfig.Tags and per-role push rules, falling back to push_policy.
	script.WriteString("  if [[ $remote_ref == refs/tags/* ]]; then\n")
	for _, rule := range []string{"deny", "allow"} {
		for _, key := range g.BranchKeys() {
			b := g.Branches[key]
			if b.Tags == "" || b.Push != rule {
				continue
			}
			tagPat := bashGlobExpr("refs/tags/" + b.Tags)
			if rule == "deny" {
				fmt.Fprintf(&script, "    if [[ $remote_ref == %s ]]; then deny; fi\n", tagPat)
			} else {
				fmt.Fprintf(&script, "    if [[ $remote_ref == %s ]]; then continue; fi\n", tagPat)
			}
		}
	}
	if g.PushPolicy == "allow" {
		script.WriteString("    continue\n")
	} else {
		script.WriteString("    deny\n")
	}
	script.WriteString("  fi\n")

	if g.PushPolicy == "allow" {
		script.WriteString("  [[ $remote_ref == refs/heads/* ]] || continue\n")
	} else {
		script.WriteString("  [[ $remote_ref == refs/heads/* ]] || deny\n")
	}

	// Priority matches IsFeaturePushDenied:
	// 1. explicit push: "deny"
	for _, key := range g.BranchKeys() {
		b := g.Branches[key]
		if b.Push != "deny" {
			continue
		}
		for _, glob := range b.Patterns(key) {
			pattern := bashGlobExpr("refs/heads/" + glob)
			fmt.Fprintf(&script, "  if [[ $remote_ref == %s || $local_ref == %s ]]; then deny; fi\n", pattern, pattern)
		}
	}
	// 2. explicit push: "allow" on project branches (into == "")
	for _, key := range g.BranchKeys() {
		b := g.Branches[key]
		if b.Into != "" || b.Push != "allow" {
			continue
		}
		for _, glob := range b.Patterns(key) {
			fmt.Fprintf(&script, "  if [[ $remote_ref == %s ]]; then continue; fi\n", bashGlobExpr("refs/heads/"+glob))
		}
	}
	// 3. GuardedBranches() when push_policy != "allow"
	if g.PushPolicy != "allow" {
		for _, pat := range g.GuardedBranches() {
			fmt.Fprintf(&script, "  if [[ $remote_ref == %s ]]; then deny; fi\n", bashGlobExpr("refs/heads/"+pat))
		}
	}
	// 4. explicit push: "allow" on task branches (into != "")
	for _, key := range g.BranchKeys() {
		b := g.Branches[key]
		if b.Into == "" || b.Push != "allow" {
			continue
		}
		for _, glob := range b.Patterns(key) {
			fmt.Fprintf(&script, "  if [[ $remote_ref == %s ]]; then continue; fi\n", bashGlobExpr("refs/heads/"+glob))
		}
	}
	// 5. fallback push_policy
	switch g.PushPolicy {
	case "feature-only", "allow":
	default:
		script.WriteString("  deny\n")
	}
	return script.String() + "done\n"
}

func installHooks(ctx context.Context, git core.GitRunner, root, commit, push string) (map[string]string, error) {
	if hp := CoreHooksPath(ctx, git, root); hp != "" {
		msg := fmt.Sprintf("skipped (core.hooksPath=%s)", hp)
		return map[string]string{
			"pre-commit": msg,
			"pre-push":   msg,
		}, nil
	}
	commonDir, err := core.GitCommonDir(ctx, git, root)
	if err != nil {
		return nil, err
	}
	hooksDir := filepath.Join(commonDir, "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return nil, err
	}
	hooks := map[string]string{
		"pre-commit": commit,
		"pre-push":   push,
	}
	results := make(map[string]string, 2)
	for name, body := range hooks {
		hookPath := filepath.Join(hooksDir, name)
		info, lerr := os.Lstat(hookPath)
		if lerr == nil {
			if !info.Mode().IsRegular() {
				results[name] = "skipped (non-regular hook)"
				continue
			}
			existing, rerr := os.ReadFile(hookPath)
			if rerr != nil {
				return nil, rerr
			}
			if !isAnyManagedHook(string(existing)) {
				results[name] = "skipped (custom hook exists)"
				continue
			}
		} else if !os.IsNotExist(lerr) {
			return nil, lerr
		}
		if err := core.WriteFileAtomic(hookPath, []byte(body), 0o755); err != nil {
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
		if !isAnyManagedHook(string(existing)) {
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

// CoreHooksPath returns the configured git core.hooksPath if it points to a custom directory
// (different from the default <commonDir>/hooks). When git is nil, it falls back to reading
// <commonDir>/config directly from the filesystem.
func CoreHooksPath(ctx context.Context, git core.GitRunner, root string) string {
	var hp, commonDir string
	if git != nil {
		var err error
		commonDir, err = core.GitCommonDir(ctx, git, root)
		if err != nil {
			return ""
		}
		out, err := git.Run(ctx, root, "config", "--get", "core.hooksPath")
		if err != nil {
			return ""
		}
		hp = strings.TrimSpace(out)
	} else {
		var ok bool
		_, commonDir, ok = ResolveGitDirsNoGit(root)
		if !ok {
			return ""
		}
		hp = readCoreHooksPath(filepath.Join(commonDir, "config"))
	}
	if hp == "" {
		return ""
	}
	resolved := hp
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(root, resolved)
	}
	resolved = filepath.Clean(resolved)
	if r, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = r
	}
	defaultHooks := filepath.Clean(filepath.Join(commonDir, "hooks"))
	if r, err := filepath.EvalSymlinks(defaultHooks); err == nil {
		defaultHooks = r
	}
	if resolved == defaultHooks {
		return ""
	}
	return hp
}

// HasManagedHooks reports whether root's active git hooks directory contains any Orca-managed hook.
func HasManagedHooks(ctx context.Context, git core.GitRunner, root string) bool {
	if git == nil {
		git = core.NewExecGitRunner()
	}
	var hooksDir string
	if hp := CoreHooksPath(ctx, git, root); hp != "" {
		if filepath.IsAbs(hp) {
			hooksDir = filepath.Clean(hp)
		} else {
			hooksDir = filepath.Clean(filepath.Join(root, hp))
		}
	} else {
		commonDir, err := core.GitCommonDir(ctx, git, root)
		if err != nil {
			return false
		}
		hooksDir = filepath.Join(commonDir, "hooks")
	}
	for _, name := range []string{"pre-commit", "pre-push"} {
		data, err := os.ReadFile(filepath.Join(hooksDir, name))
		if err == nil && strings.Contains(string(data), ManagedHookMarker) {
			return true
		}
	}
	return false
}

// HooksInstalledNoGit inspects root's git hooks purely via filesystem (no git subprocess).
// Supports standard .git dirs, worktree/submodule .git files (with commondir), and core.hooksPath.
// Returns (isGitRepo, bothPreCommitAndPrePushManaged).
func HooksInstalledNoGit(root string) (bool, bool) {
	isGit, installed, _ := InspectHooksNoGit(root)
	return isGit, installed
}

// ResolveGitDirsNoGit resolves a repository's gitDir and commonDir purely via filesystem
// (no git subprocess). Supports standard .git dirs, worktree/submodule .git files, and commondir.
func ResolveGitDirsNoGit(root string) (gitDir, commonDir string, ok bool) {
	gitPath := filepath.Join(root, ".git")
	info, err := os.Lstat(gitPath)
	if err != nil {
		return "", "", false
	}
	if info.IsDir() {
		gitDir = gitPath
	} else if info.Mode().IsRegular() {
		raw, err := os.ReadFile(gitPath)
		if err != nil {
			return "", "", false
		}
		line := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(line, "gitdir:") {
			return "", "", false
		}
		target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if target == "" {
			return "", "", false
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(root, target)
		}
		gitDir = filepath.Clean(target)
	} else {
		return "", "", false
	}

	commonDir = gitDir
	if raw, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		if rel := strings.TrimSpace(string(raw)); rel != "" {
			if filepath.IsAbs(rel) {
				commonDir = filepath.Clean(rel)
			} else {
				commonDir = filepath.Clean(filepath.Join(gitDir, rel))
			}
		}
	}
	return gitDir, commonDir, true
}

// InspectHooksNoGit inspects root's git hooks purely via filesystem (no git subprocess).
// Returns (isGitRepo, bothCurrentManaged, hasLegacyOrcaHooks).
func InspectHooksNoGit(root string) (bool, bool, bool) {
	_, commonDir, ok := ResolveGitDirsNoGit(root)
	if !ok {
		return false, false, false
	}

	hooksDir := filepath.Join(commonDir, "hooks")
	if hp := readCoreHooksPath(filepath.Join(commonDir, "config")); hp != "" {
		if filepath.IsAbs(hp) {
			hooksDir = filepath.Clean(hp)
		} else {
			hooksDir = filepath.Clean(filepath.Join(root, hp))
		}
	}

	allCurrent := true
	hasLegacy := false
	for _, name := range []string{"pre-commit", "pre-push"} {
		data, err := os.ReadFile(filepath.Join(hooksDir, name))
		if err != nil {
			allCurrent = false
			continue
		}
		text := string(data)
		if !strings.Contains(text, ManagedHookMarker) {
			allCurrent = false
			if isLegacyManagedHook(text) {
				hasLegacy = true
			}
		}
	}
	return true, allCurrent, hasLegacy
}

func readCoreHooksPath(configPath string) string {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}
	inCore := false
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section := strings.ToLower(strings.TrimSpace(trimmed[1 : len(trimmed)-1]))
			inCore = section == "core"
			continue
		}
		if !inCore {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "hookspath") {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}
