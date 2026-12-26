"""Deterministic quality gates, write-zone checks, and git guardrails for Orca flow."""
import argparse
import hashlib
import json
import os
import re
import stat
import subprocess
import sys
import time
from pathlib import Path

from feature_worktree import git_value

FORBIDDEN_SECRET_FILES = (
    re.compile(r"(?:^|/)\.env(?:\.[^/]+)?$"),
    re.compile(r"(?:^|/)(?:id_rsa|id_ed25519|id_ecdsa|id_dsa)$"),
    re.compile(r"\.(?:pem|key|p12|pfx)$", re.IGNORECASE),
    re.compile(r"(?:^|/)credentials\.json$", re.IGNORECASE),
)
ALLOWED_ENV_EXAMPLES = re.compile(r"(?:^|/)\.env(?:\.[^/]+)*\.(?:example|sample|template|dist)$", re.IGNORECASE)

SECRET_PATTERNS = (
    ("private key", re.compile(r"-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----")),
    ("AWS access key", re.compile(r"\b(?:AKIA|ASIA)[0-9A-Z]{16}\b")),
    ("GitHub token", re.compile(r"\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}\b")),
    ("GitHub PAT", re.compile(r"\bgithub_pat_[A-Za-z0-9_]{22,}\b")),
    ("API secret key", re.compile(r"\bsk-(?:proj-|ant-api\d+-)?[A-Za-z0-9_-]{20,}\b")),
    ("Slack token", re.compile(r"\bxox[baprs]-[A-Za-z0-9-]{10,}\b")),
    ("Google API key", re.compile(r"\bAIza[0-9A-Za-z\-_]{35}\b")),
    ("Stripe live key", re.compile(r"\b(?:sk|rk)_live_[0-9a-zA-Z]{24,}\b")),
)

ALLOW_SECRET_MARKER = "gate:allow-secret"
MANAGED_HOOK_MARKER = "# orca-git-guardrail"

def _pre_commit_hook(protected_branches=None):
    branches = []
    for name in ("main", "master", *(protected_branches or ())):
        if name and name not in branches:
            branches.append(name)
    checks = " || ".join(f'[[ "$branch" == "{b}" ]]' for b in branches)
    return f"""#!/usr/bin/env bash
{MANAGED_HOOK_MARKER}
set -euo pipefail
if [[ "${{ORCA_ALLOW_MAIN_COMMIT:-0}}" == "1" ]]; then
    exit 0
fi
branch=$(git symbolic-ref --short HEAD 2>/dev/null || true)
if {checks}; then
    echo "Orca guardrail: прямые коммиты в $branch заблокированы. Используй ветку фичи или ORCA_ALLOW_MAIN_COMMIT=1." >&2
    exit 1
fi
"""


PRE_COMMIT_HOOK = _pre_commit_hook()

PRE_PUSH_HOOK = f"""#!/usr/bin/env bash
{MANAGED_HOOK_MARKER}
set -euo pipefail
if [[ "${{ORCA_ALLOW_PUSH:-0}}" == "1" ]]; then
    exit 0
fi
echo "Orca guardrail: git push заблокирован. Для явного пуша пользователем задай ORCA_ALLOW_PUSH=1." >&2
exit 1
"""


def _git_lines(root, *args):
    out = subprocess.check_output(["git", *args], cwd=root, text=True, stderr=subprocess.PIPE)
    return [line for line in out.splitlines() if line]


def _status_paths(root):
    out = subprocess.check_output(
        ["git", "status", "--porcelain", "-uall"], cwd=root, text=True, stderr=subprocess.PIPE
    )
    paths = []
    for line in out.splitlines():
        if not line:
            continue
        raw = line[3:]
        if " -> " in raw:
            raw = raw.split(" -> ", 1)[1]
        paths.append(raw.strip('"'))
    return paths


def file_digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest() if path.is_file() else None


def check_write_zones(root, slug, role, base_sha, end_sha, *, expected_digests=None):
    """Enforce strict write-zone boundaries for Builder and Reviewer."""
    root = Path(root)
    feature_prefix = f"docs/features/{slug}/"
    expected_digests = expected_digests or {}

    if role == "builder":
        forbidden = {
            f"{feature_prefix}spec.md",
            f"{feature_prefix}analysis.md",
            f"{feature_prefix}review.md",
            f"{feature_prefix}summary.md",
        }
        committed = set(_git_lines(root, "diff", "--name-only", f"{base_sha}..{end_sha}"))
        violated = sorted(committed & forbidden)
        if violated:
            raise ValueError(f"Нарушение зоны записи Builder (закоммичены чужие артефакты): {', '.join(violated)}.")
        for rel, expected in expected_digests.items():
            actual = file_digest(root / rel)
            if expected is not None and actual != expected:
                raise ValueError(f"Нарушение зоны записи Builder: файл {rel} был изменён.")
    elif role == "reviewer":
        head = git_value(root, "rev-parse", "HEAD")
        if head != end_sha:
            raise ValueError("Нарушение зоны записи Reviewer: HEAD изменился во время ревью.")
        dirty = [p for p in _status_paths(root) if not p.startswith(feature_prefix)]
        if dirty:
            raise ValueError(f"Нарушение зоны записи Reviewer (изменены файлы вне review.md): {', '.join(dirty[:5])}.")
        for rel, expected in expected_digests.items():
            actual = file_digest(root / rel)
            if expected is not None and actual != expected:
                raise ValueError(f"Нарушение зоны записи Reviewer: файл {rel} был изменён.")
    else:
        raise ValueError(f"Неизвестная роль для проверки зоны записи: {role}.")


def check_secrets(root, base_sha, end_sha):
    """Fail if forbidden secret files or high-confidence secret patterns appear in BASE..END."""
    root = Path(root)
    changed = _git_lines(root, "diff", "--name-only", f"{base_sha}..{end_sha}")
    bad_files = []
    for rel in changed:
        if ALLOWED_ENV_EXAMPLES.search(rel):
            continue
        if any(rx.search(rel) for rx in FORBIDDEN_SECRET_FILES):
            bad_files.append(rel)
    if bad_files:
        raise ValueError(f"Гейт секретов: запрещённые файлы в коммитах: {', '.join(bad_files)}.")

    diff = subprocess.check_output(
        ["git", "diff", "-U0", f"{base_sha}..{end_sha}"],
        cwd=root,
        text=True,
        errors="replace",
        stderr=subprocess.PIPE,
    )
    current_file = ""
    findings = []
    for line in diff.splitlines():
        if line.startswith("+++ b/"):
            current_file = line[6:]
            continue
        if not line.startswith("+") or line.startswith("+++"):
            continue
        added = line[1:]
        if ALLOW_SECRET_MARKER in added:
            continue
        for label, rx in SECRET_PATTERNS:
            if rx.search(added):
                findings.append(f"{label} в {current_file or 'diff'}")
                break
    if findings:
        unique = list(dict.fromkeys(findings))[:5]
        raise ValueError(f"Гейт секретов: найдены возможные секреты — {'; '.join(unique)}.")


def load_gate_config(root):
    root = Path(root)
    for rel in (".orca-gates.json", "docs/agent-workflow/gates.json"):
        cfg = root / rel
        if cfg.is_file():
            data = json.loads(cfg.read_text())
            if not isinstance(data, dict):
                raise ValueError(f"Неверный формат {rel}: ожидается JSON-объект.")
            return data
    return {}


def check_workspace_write_zones(
    root, slug, role, cfg, repos_state, end_shas, *, expected_digests=None, readonly_heads=None
):
    """Enforce write-zone boundaries across workspace root and mounted child repositories."""
    import workspace as ws
    root = Path(root)
    feature_prefix = f"docs/features/{slug}/"
    expected_digests = expected_digests or {}
    readonly_heads = readonly_heads or {}

    if role == "builder":
        if ws.WORKSPACE_REPO_NAME in repos_state:
            forbidden = {
                f"{feature_prefix}spec.md",
                f"{feature_prefix}analysis.md",
                f"{feature_prefix}review.md",
                f"{feature_prefix}summary.md",
            }
            ws_base = repos_state[ws.WORKSPACE_REPO_NAME]["base"]
            ws_end = end_shas[ws.WORKSPACE_REPO_NAME]
            committed = set(_git_lines(root, "diff", "--name-only", f"{ws_base}..{ws_end}"))
            violated = sorted(committed & forbidden)
            if violated:
                raise ValueError(f"Нарушение зоны записи Builder (закоммичены чужие артефакты): {', '.join(violated)}.")
        for rel, expected in expected_digests.items():
            actual = file_digest(root / rel)
            if expected is not None and actual != expected:
                raise ValueError(f"Нарушение зоны записи Builder: файл {rel} был изменён.")
        for name, expected_head in readonly_heads.items():
            wt = root / cfg["repos_dir"] / name
            if not wt.is_dir():
                continue
            head = git_value(wt, "rev-parse", "HEAD")
            if head != expected_head:
                raise ValueError(
                    f"Нарушение зоны записи Builder: не указанный в spec.md репозиторий «{name}» получил коммиты."
                )
            dirty = _status_paths(wt)
            if dirty:
                raise ValueError(
                    f"Нарушение зоны записи Builder: изменены файлы в не указанном в spec.md репо «{name}»: {', '.join(dirty[:5])}."
                )
    elif role == "reviewer":
        dirty = [p for p in _status_paths(root) if not p.startswith(feature_prefix)]
        if dirty:
            raise ValueError(f"Нарушение зоны записи Reviewer (изменены файлы вне review.md): {', '.join(dirty[:5])}.")
        for rel, expected in expected_digests.items():
            actual = file_digest(root / rel)
            if expected is not None and actual != expected:
                raise ValueError(f"Нарушение зоны записи Reviewer: файл {rel} был изменён.")
        for name, expected_end in end_shas.items():
            wt = ws.repo_worktree_path(root, cfg, name)
            head = git_value(wt, "rev-parse", "HEAD")
            if head != expected_end:
                raise ValueError(f"Нарушение зоны записи Reviewer: HEAD репо «{name}» изменился во время ревью.")
            if name != ws.WORKSPACE_REPO_NAME:
                dirty_repo = _status_paths(wt)
                if dirty_repo:
                    raise ValueError(
                        f"Нарушение зоны записи Reviewer: изменены файлы в репо «{name}»: {', '.join(dirty_repo[:5])}."
                    )
        for name, expected_head in readonly_heads.items():
            wt = root / cfg["repos_dir"] / name
            if not wt.is_dir():
                continue
            if git_value(wt, "rev-parse", "HEAD") != expected_head or _status_paths(wt):
                raise ValueError(f"Нарушение зоны записи Reviewer: изменён read-only репозиторий «{name}».")
    else:
        raise ValueError(f"Неизвестная роль для проверки зоны записи: {role}.")


def check_workspace_secrets(root, cfg, repos_state, end_shas):
    """Run check_secrets across every affected repository (including root workspace if affected)."""
    import workspace as ws
    root = Path(root)
    for name in sorted(repos_state):
        wt = ws.repo_worktree_path(root, cfg, name)
        base_sha = repos_state[name]["base"]
        end_sha = end_shas[name]
        try:
            check_secrets(wt, base_sha, end_sha)
        except ValueError as exc:
            raise ValueError(f"[{name}] {exc}") from exc


def check_project_gate(root, *, fallback_checks=None, fallback_timeout=120):
    """Run optional deterministic routine checks configured in .orca-gates.json (or fallback)."""
    cfg = load_gate_config(root)
    commands = cfg.get("routine_checks") if cfg else None
    if commands is None:
        commands = fallback_checks or []
    timeout = int(cfg.get("timeout_seconds", fallback_timeout)) if cfg else int(fallback_timeout)
    for cmd in commands:
        if not isinstance(cmd, str) or not cmd.strip():
            continue
        try:
            proc = subprocess.run(
                cmd,
                cwd=root,
                shell=True,
                text=True,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                timeout=timeout,
            )
        except subprocess.TimeoutExpired as exc:
            raise ValueError(f"Гейт проекта: таймаут ({timeout}s) на команде `{cmd}`.") from exc
        if proc.returncode != 0:
            tail = "\n".join((proc.stdout or "").strip().splitlines()[-8:])
            detail = f"\n{tail}" if tail else ""
            raise ValueError(f"Гейт проекта не прошёл (`{cmd}`, код {proc.returncode}).{detail}")


def check_workspace_project_gates(root, cfg, affected_names):
    """Run per-repo routine checks (local .orca-gates.json priority, workspace.json fallback) plus root gate."""
    import workspace as ws
    root = Path(root)
    for name in sorted(affected_names):
        if name == ws.WORKSPACE_REPO_NAME:
            continue
        wt = root / cfg["repos_dir"] / name
        info = cfg["repos"][name]
        try:
            check_project_gate(
                wt,
                fallback_checks=info.get("routine_checks"),
                fallback_timeout=info.get("timeout_seconds", 120),
            )
        except ValueError as exc:
            raise ValueError(f"[{name}] {exc}") from exc
    check_project_gate(root)


def extract_review_issues(report_path):
    """Extract normalized issue fingerprints from review.md for repeat-rejection detection."""
    text = Path(report_path).read_text()
    sections = re.split(r"^## (.+)$", text, flags=re.MULTILINE)
    issues = []
    for name, body in zip(sections[1::2], sections[2::2]):
        axis = name.strip()
        if axis not in ("Spec", "Standards"):
            continue
        for raw in body.splitlines():
            line = raw.strip()
            if not line.startswith("- "):
                continue
            lower = line.lower()
            if lower.startswith(f"- итог {axis.lower()} —"):
                continue
            if any(ok in lower for ok in ("→ выполнено", "→ ok", "→ ок", "→ соответствует", "→ принято", "замечаний нет", "нарушений нет")):
                continue
            norm = re.sub(r"\b[0-9a-f]{7,40}\b", "<sha>", lower)
            norm = re.sub(r":\d+\b", ":<n>", norm)
            norm = re.sub(r"[^a-zа-яё0-9]+", " ", norm).strip()
            if len(norm) >= 12:
                issues.append(norm)
    return list(dict.fromkeys(issues))


def is_repeated_rejection(prev_issues, curr_issues):
    """Return True if two consecutive rejections share substantially the same core issues."""
    prev = set(prev_issues or ())
    curr = set(curr_issues or ())
    if not prev or not curr:
        return False
    if prev == curr:
        return True
    overlap = len(prev & curr)
    if overlap / max(len(prev), len(curr)) >= 0.6:
        return True
    # Token-level Jaccard fallback for slightly rephrased identical issues.
    prev_tokens = {tok for item in prev for tok in item.split() if len(tok) > 3}
    curr_tokens = {tok for item in curr for tok in item.split() if len(tok) > 3}
    if not prev_tokens or not curr_tokens:
        return False
    union = prev_tokens | curr_tokens
    return (len(prev_tokens & curr_tokens) / len(union)) >= 0.65


def record_metric(root, slug, state, event):
    """Append one compact JSONL telemetry record per milestone event into git common dir."""
    root = Path(root)
    common_dir = Path(git_value(root, "rev-parse", "--git-common-dir"))
    if not common_dir.is_absolute():
        common_dir = (root / common_dir).resolve()
    entry = {
        "ts": int(time.time()),
        "slug": slug,
        "event": event,
        "fixes": int(state.get("fixes", 0)),
        "fallbacks": int(state.get("fallbacks", 0)),
        "repeated_rejection": bool(state.get("repeated_rejection", False)),
    }
    metrics_file = common_dir / "orca-metrics.jsonl"
    with metrics_file.open("a", encoding="utf-8") as fh:
        fh.write(json.dumps(entry, ensure_ascii=False) + "\n")
    return metrics_file


def install_git_guardrails(root, *, protected_branches=None):
    """Install non-destructive pre-commit and pre-push guardrail hooks in .git/hooks."""
    root = Path(root)
    common_dir = Path(git_value(root, "rev-parse", "--git-common-dir"))
    if not common_dir.is_absolute():
        common_dir = (root / common_dir).resolve()
    hooks_dir = common_dir / "hooks"
    hooks_dir.mkdir(parents=True, exist_ok=True)
    pre_commit = _pre_commit_hook(protected_branches)
    results = {}
    for name, body in (("pre-commit", pre_commit), ("pre-push", PRE_PUSH_HOOK)):
        hook = hooks_dir / name
        if hook.exists():
            existing = hook.read_text(errors="ignore")
            if MANAGED_HOOK_MARKER not in existing:
                results[name] = "skipped (custom hook exists)"
                continue
        hook.write_text(body)
        hook.chmod(hook.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
        results[name] = "installed"
    return results


def uninstall_git_guardrails(root):
    """Remove only Orca-managed pre-commit/pre-push hooks; preserve custom hooks."""
    root = Path(root)
    common_dir = Path(git_value(root, "rev-parse", "--git-common-dir"))
    if not common_dir.is_absolute():
        common_dir = (root / common_dir).resolve()
    hooks_dir = common_dir / "hooks"
    results = {}
    for name in ("pre-commit", "pre-push"):
        hook = hooks_dir / name
        if not hook.exists():
            results[name] = "absent"
            continue
        existing = hook.read_text(errors="ignore")
        if MANAGED_HOOK_MARKER not in existing:
            results[name] = "skipped (custom hook)"
            continue
        hook.unlink()
        results[name] = "removed"
    return results


def install_workspace_guardrails(root):
    """Install git guardrails in workspace root and every existing repository in workspace.json."""
    import workspace as ws
    cfg = ws.load_config(root)
    out = {
        "workspace": install_git_guardrails(root, protected_branches=(cfg["default_branch"],)),
        "repos": {},
    }
    for name, info in sorted(cfg["repos"].items()):
        repo_path = Path(info["main_path"])
        if ws._is_git_repo(repo_path):
            out["repos"][name] = install_git_guardrails(
                repo_path, protected_branches=(info["default_branch"],)
            )
        else:
            out["repos"][name] = "skipped (repo not found)"
    return out


def main():
    parser = argparse.ArgumentParser(description="Orca deterministic gates and git guardrails.")
    sub = parser.add_subparsers(dest="cmd", required=True)
    hooks_p = sub.add_parser("install-hooks", help="Install pre-commit/pre-push guardrails.")
    hooks_p.add_argument("--only-current", action="store_true", help="Install only in current repo.")
    check_p = sub.add_parser("check", help="Run secret and project gates on BASE..END.")
    check_p.add_argument("base")
    check_p.add_argument("end", nargs="?", default="HEAD")
    args = parser.parse_args()
    root = Path(git_value(Path.cwd(), "rev-parse", "--show-toplevel"))
    if args.cmd == "install-hooks":
        if not args.only_current and (root / "workspace.json").is_file():
            print(json.dumps(install_workspace_guardrails(root), ensure_ascii=False))
        else:
            print(json.dumps(install_git_guardrails(root), ensure_ascii=False))
    elif args.cmd == "check":
        check_secrets(root, args.base, args.end)
        check_project_gate(root)
        print("PASS")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
