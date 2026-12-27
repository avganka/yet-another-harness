"""Multi-repo workspace configuration, worktree management, and CLI helpers."""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path

from feature_worktree import git_value, purge_disposable_ignored

CONFIG_NAME = "workspace.json"
LOCAL_CONFIG_NAME = "workspace.local.json"
DEFAULT_REPOS_DIR = "repos"
WORKSPACE_REPO_NAME = "workspace"
SERVICES_DOC = "docs/workspace-services.md"
SKILL_OWNER_MARKER = ".orca-workspace-owner"
SERVICE_PROFILE_FILES = (
    "ARCHITECTURE.md",
    "AGENTS.md",
    "CODING_STANDARDS.md",
    "GLOSSARY.md",
    "DESIGN.md",
    ".orca-gates.json",
)
VALID_REPO_KINDS = ("frontend", "backend", "service", "auto")
CORE_SKILL_NAMES = frozenset({
    "builder",
    "de-slop",
    "orchestrator",
    "planner",
    "project-init",
    "researcher",
    "retro",
    "reviewer",
    "test-cull",
    "ui-design",
})
FRONTEND_PACKAGES = {
    "react": "react",
    "react-dom": "react",
    "next": "nextjs",
    "vue": "vue",
    "nuxt": "nuxt",
    "svelte": "svelte",
    "@sveltejs/kit": "sveltekit",
    "solid-js": "solid",
    "astro": "astro",
    "@angular/core": "angular",
    "preact": "preact",
    "@builder.io/qwik": "qwik",
    "lit": "lit",
    "@remix-run/react": "remix",
    "react-router": "react-router",
    "gatsby": "gatsby",
    "vite": "vite",
    "tailwindcss": "tailwind",
    "@tailwindcss/vite": "tailwind",
    "@tailwindcss/postcss": "tailwind",
    "@mui/material": "mui",
    "@chakra-ui/react": "chakra-ui",
    "antd": "antd",
    "storybook": "storybook",
    "@storybook/react": "storybook",
    "@storybook/vue3": "storybook",
}
BROWSER_TEST_PACKAGES = {
    "playwright": "playwright",
    "@playwright/test": "playwright",
    "cypress": "cypress",
}
FRONTEND_CONFIG_GLOBS = (
    ("next.config.*", "nextjs"),
    ("nuxt.config.*", "nuxt"),
    ("svelte.config.*", "svelte"),
    ("astro.config.*", "astro"),
    ("vite.config.*", "vite"),
    ("tailwind.config.*", "tailwind"),
    ("angular.json", "angular"),
    ("index.html", "html"),
    ("src/index.html", "html"),
    ("public/index.html", "html"),
)
REPO_NAME_RE = re.compile(r"^[a-z0-9][a-z0-9._-]*$")
SHA_RE = re.compile(r"^[a-f0-9]{7,64}$")


def _validate_repo_kind(kind: str | None) -> str | None:
    if kind is None:
        return None
    normalized = str(kind).strip().lower()
    if not normalized:
        return None
    if normalized not in VALID_REPO_KINDS:
        allowed = ", ".join(VALID_REPO_KINDS)
        raise ValueError(f"Недопустимый kind «{kind}»: ожидается одно из ({allowed}).")
    return normalized


def detect_repo_kind(repo_path: Path, configured_kind: str | None = None) -> dict:
    """Detect whether a repository is frontend/UI from files & dependencies, with optional config override."""
    repo_path = Path(repo_path)
    override = _validate_repo_kind(configured_kind)
    ui_stack: list[str] = []
    browser_tools: list[str] = []
    signals: list[str] = []

    def add_unique(target: list[str], value: str) -> None:
        if value not in target:
            target.append(value)

    has_design_doc = (repo_path / "DESIGN.md").is_file()
    if has_design_doc:
        add_unique(signals, "DESIGN.md")

    pkg_file = repo_path / "package.json"
    if pkg_file.is_file():
        try:
            pkg = json.loads(pkg_file.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            pkg = {}
        if isinstance(pkg, dict):
            deps: dict[str, object] = {}
            for section in ("dependencies", "devDependencies", "peerDependencies"):
                block = pkg.get(section)
                if isinstance(block, dict):
                    deps.update(block)
            for dep in sorted(deps):
                if dep in FRONTEND_PACKAGES:
                    tag = FRONTEND_PACKAGES[dep]
                    add_unique(ui_stack, tag)
                    add_unique(signals, f"package.json:{dep}")
                elif dep.startswith("@radix-ui/"):
                    add_unique(ui_stack, "radix-ui")
                    add_unique(signals, "package.json:@radix-ui/*")
                if dep in BROWSER_TEST_PACKAGES:
                    add_unique(browser_tools, BROWSER_TEST_PACKAGES[dep])

    if repo_path.is_dir():
        for pattern, tag in FRONTEND_CONFIG_GLOBS:
            matched = False
            if "*" in pattern:
                matched = any(p.is_file() for p in repo_path.glob(pattern))
            else:
                matched = (repo_path / pattern).is_file()
            if matched:
                add_unique(ui_stack, tag)
                add_unique(signals, pattern)

    if override and override != "auto":
        kind = override
        is_frontend = kind == "frontend"
        kind_source = "config"
    elif signals:
        kind = "frontend"
        is_frontend = True
        kind_source = "auto"
    else:
        kind = "service"
        is_frontend = False
        kind_source = "auto"

    return {
        "kind": kind,
        "is_frontend": is_frontend,
        "kind_source": kind_source,
        "ui_stack": ui_stack,
        "browser_tools": browser_tools,
        "has_design_doc": has_design_doc,
        "signals": signals,
    }


def list_service_skills(workspace_root: Path, service_name: str) -> list[str]:
    """Return synced workspace skill directory names owned by `service_name`."""
    dst_root = Path(workspace_root) / ".agents" / "skills"
    if not dst_root.is_dir():
        return []
    owned: list[str] = []
    for child in sorted(dst_root.iterdir()):
        marker = child / SKILL_OWNER_MARKER
        if child.is_dir() and marker.is_file() and marker.read_text(encoding="utf-8").strip() == service_name:
            owned.append(child.name)
    return owned


def list_custom_skills(repo_root: Path) -> list[str]:
    """Return non-core skill names inside `<repo_root>/.agents/skills/`."""
    skills_root = Path(repo_root) / ".agents" / "skills"
    if not skills_root.is_dir():
        return []
    found: list[str] = []
    for child in sorted(skills_root.iterdir()):
        if child.is_dir() and (child / "SKILL.md").is_file() and child.name not in CORE_SKILL_NAMES:
            found.append(child.name)
    return found


def main_checkout(root: Path) -> Path:
    """Return the primary checkout path of the Git repository containing root."""
    raw = git_value(root, "worktree", "list", "--porcelain", "-z")
    first = raw.split("\0")[0]
    if not first.startswith("worktree "):
        return Path(git_value(root, "rev-parse", "--show-toplevel")).resolve()
    return Path(first.removeprefix("worktree ")).resolve()


def config_path(root: Path) -> Path:
    return Path(root) / CONFIG_NAME


def is_workspace(root: Path) -> bool:
    return config_path(root).is_file()


def _validate_repos_dir(value: str) -> str:
    if not isinstance(value, str) or not value.strip():
        raise ValueError("Поле repos_dir в workspace.json должно быть непустой строкой.")
    rel = Path(value)
    if rel.is_absolute() or ".." in rel.parts or value in (".", "./"):
        raise ValueError(f"Недопустимый repos_dir в workspace.json: {value}")
    return value.strip("/")


def _validate_repo_name(name: str, *, allow_reserved: bool = False) -> str:
    if not isinstance(name, str) or not REPO_NAME_RE.fullmatch(name):
        raise ValueError(
            f"Недопустимое имя репозитория «{name}»: используй строчные латинские буквы, цифры, '.', '_' или '-'."
        )
    if not allow_reserved and name == WORKSPACE_REPO_NAME:
        raise ValueError(
            f"Имя «{WORKSPACE_REPO_NAME}» зарезервировано для корня workspace. Укажи другое имя сервиса (--name)."
        )
    return name


def load_config(root: Path) -> dict:
    """Load workspace.json merged with optional workspace.local.json overrides."""
    root = Path(root).resolve()
    cfg_file = config_path(root)
    if not cfg_file.is_file():
        raise ValueError(f"Не найден {CONFIG_NAME} в {root}.")
    data = json.loads(cfg_file.read_text(encoding="utf-8"))
    if not isinstance(data, dict):
        raise ValueError(f"Неверный формат {CONFIG_NAME}: ожидается JSON-объект.")
    repos_dir = _validate_repos_dir(data.get("repos_dir", DEFAULT_REPOS_DIR))
    raw_repos = data.get("repos", {})
    if not isinstance(raw_repos, dict):
        raise ValueError(f"Поле repos в {CONFIG_NAME} должно быть объектом.")

    base_dir = main_checkout(root)
    local_override = {}
    for candidate in (root / LOCAL_CONFIG_NAME, base_dir / LOCAL_CONFIG_NAME):
        if candidate.is_file():
            loaded = json.loads(candidate.read_text(encoding="utf-8"))
            if isinstance(loaded, dict):
                local_override = loaded.get("repos", loaded) if isinstance(loaded.get("repos"), dict) else loaded
            break

    repos = {}
    for name, entry in raw_repos.items():
        _validate_repo_name(name)
        if isinstance(entry, str):
            entry = {"path": entry}
        if not isinstance(entry, dict) or not entry.get("path"):
            raise ValueError(f"Для репозитория «{name}» в {CONFIG_NAME} нужен параметр path.")
        merged = dict(entry)
        if isinstance(local_override.get(name), dict):
            merged.update(local_override[name])
        elif isinstance(local_override.get(name), str):
            merged["path"] = local_override[name]
        raw_path = Path(merged["path"]).expanduser()
        resolved = raw_path.resolve() if raw_path.is_absolute() else (base_dir / raw_path).resolve()
        default_branch = str(merged.get("default_branch") or "main").strip()
        if not default_branch:
            raise ValueError(f"Для репозитория «{name}» не задана default_branch.")
        kind = _validate_repo_kind(merged.get("kind"))
        repos[name] = {
            "name": name,
            "path": merged["path"],
            "main_path": str(resolved),
            "default_branch": default_branch,
            "kind": kind,
            "routine_checks": merged.get("routine_checks") or [],
            "timeout_seconds": int(merged.get("timeout_seconds", 120)),
            "preview_command": merged.get("preview_command"),
            "preview_url": merged.get("preview_url"),
            "preview_ready_timeout": merged.get("preview_ready_timeout"),
        }
    return {
        "repos_dir": repos_dir,
        "base_dir": str(base_dir),
        "default_branch": str(data.get("default_branch") or "main").strip() or "main",
        "repos": repos,
    }


def repo_worktree_path(root: Path, cfg: dict, name: str) -> Path:
    if name == WORKSPACE_REPO_NAME:
        return Path(root).resolve()
    return (Path(root) / cfg["repos_dir"] / name).resolve()


def _has_commits(repo_path: Path) -> bool:
    proc = subprocess.run(
        ["git", "rev-list", "--max-count=1", "--all"],
        cwd=repo_path,
        capture_output=True,
        text=True,
        check=False,
    )
    return proc.returncode == 0 and bool(proc.stdout.strip())


def _is_git_repo(path: Path) -> bool:
    if not path.is_dir():
        return False
    proc = subprocess.run(
        ["git", "rev-parse", "--is-inside-work-tree"],
        cwd=path,
        capture_output=True,
        text=True,
        check=False,
    )
    return proc.returncode == 0 and proc.stdout.strip() == "true"


def detect_default_branch(repo_path: Path) -> str:
    """Detect the default branch of a local git repository."""
    branch = subprocess.run(
        ["git", "symbolic-ref", "--short", "HEAD"],
        cwd=repo_path,
        capture_output=True,
        text=True,
        check=False,
    )
    if branch.returncode == 0 and branch.stdout.strip():
        return branch.stdout.strip()
    for candidate in ("main", "master"):
        check = subprocess.run(
            ["git", "show-ref", "--verify", "--quiet", f"refs/heads/{candidate}"],
            cwd=repo_path,
            check=False,
        )
        if check.returncode == 0:
            return candidate
    return "main"


def _verify_repo_ready(info: dict) -> Path:
    repo_main = Path(info["main_path"])
    if not _is_git_repo(repo_main):
        raise ValueError(f"Репозиторий «{info['name']}» не найден или не является Git-репо: {repo_main}")
    if not _has_commits(repo_main):
        raise ValueError(f"В репозитории «{info['name']}» ({repo_main}) нет коммитов. Создай первый коммит.")
    branch = info["default_branch"]
    ref = subprocess.run(
        ["git", "rev-parse", "--verify", f"refs/heads/{branch}^{{commit}}"],
        cwd=repo_main,
        capture_output=True,
        text=True,
        check=False,
    )
    if ref.returncode != 0:
        raise ValueError(
            f"В репозитории «{info['name']}» нет ветки «{branch}». Проверь default_branch в {CONFIG_NAME}."
        )
    return repo_main


def _worktree_branch(wt_path: Path) -> str:
    """Return current branch name or '' if detached HEAD."""
    return git_value(wt_path, "branch", "--show-current")


def _remove_worktree(repo_main: Path, wt_path: Path, *, force: bool = False) -> None:
    args = ["worktree", "remove"]
    if force:
        args.append("--force")
    args.append(str(wt_path))
    git_value(repo_main, *args)


def prepare_readonly(root: Path) -> dict:
    """Mount detached read-only worktrees for all registered repos not yet checked out in root/repos/."""
    root = Path(root).resolve()
    cfg = load_config(root)
    container = root / cfg["repos_dir"]
    mounted = {}
    for name, info in cfg["repos"].items():
        repo_main = Path(info["main_path"])
        wt_path = container / name
        if wt_path.exists():
            if _is_git_repo(wt_path):
                mounted[name] = {
                    "path": str(wt_path),
                    "branch": _worktree_branch(wt_path) or "HEAD",
                    "head": git_value(wt_path, "rev-parse", "HEAD"),
                    "mode": "branch" if _worktree_branch(wt_path) else "detached",
                    "default_branch": info["default_branch"],
                }
            continue
        if not _is_git_repo(repo_main) or not _has_commits(repo_main):
            print(
                f"Пропускаю «{name}» ({repo_main}): репозиторий недоступен или пуст.",
                file=sys.stderr,
            )
            continue
        container.mkdir(parents=True, exist_ok=True)
        default_branch = info["default_branch"]
        ref = subprocess.run(
            ["git", "rev-parse", "--verify", f"refs/heads/{default_branch}^{{commit}}"],
            cwd=repo_main,
            capture_output=True,
            text=True,
            check=False,
        )
        start_point = f"refs/heads/{default_branch}" if ref.returncode == 0 else "HEAD"
        git_value(repo_main, "worktree", "add", "--quiet", "--detach", str(wt_path), start_point)
        mounted[name] = {
            "path": str(wt_path),
            "branch": "HEAD",
            "head": git_value(wt_path, "rev-parse", "HEAD"),
            "mode": "detached",
            "default_branch": default_branch,
        }
    return mounted


def ensure_feature_worktrees(root: Path, slug: str, affected: list[str], branch: str, existing: dict | None = None) -> tuple[dict, dict]:
    """Ensure feature branch worktrees exist for affected repos; return (repos_state, readonly_heads)."""
    root = Path(root).resolve()
    cfg = load_config(root)
    existing = existing or {}
    if not affected:
        raise ValueError("В spec.md нужно указать хотя бы один репозиторий в «Затронутые репозитории».")
    unknown = [name for name in affected if name != WORKSPACE_REPO_NAME and name not in cfg["repos"]]
    if unknown:
        raise ValueError(f"Неизвестные репозитории в spec.md: {', '.join(unknown)}. Проверь {CONFIG_NAME}.")

    container = root / cfg["repos_dir"]
    if any(name != WORKSPACE_REPO_NAME for name in affected):
        container.mkdir(parents=True, exist_ok=True)
    repos_state = {}

    for name in affected:
        prev = existing.get(name) if isinstance(existing.get(name), dict) else None
        if name == WORKSPACE_REPO_NAME:
            base_sha = (prev or {}).get("base") or git_value(root, "rev-parse", "HEAD")
            repos_state[name] = {
                "base": base_sha,
                "branch": branch,
                "default_branch": cfg["default_branch"],
                "path": str(root.resolve()),
                "is_root": True,
            }
            continue
        info = cfg["repos"][name]
        repo_main = _verify_repo_ready(info)
        default_branch = info["default_branch"]
        if branch == default_branch:
            raise ValueError(f"Ветка фичи «{branch}» совпадает с основной веткой «{default_branch}» репо «{name}».")
        wt_path = container / name

        if wt_path.exists():
            if not _is_git_repo(wt_path):
                raise ValueError(f"Путь {wt_path} занят и не является Git worktree.")
            cur_branch = _worktree_branch(wt_path)
            if cur_branch == branch:
                base_sha = (prev or {}).get("base") or git_value(repo_main, "rev-parse", f"refs/heads/{default_branch}")
                repos_state[name] = {
                    "base": base_sha,
                    "branch": branch,
                    "default_branch": default_branch,
                    "path": str(wt_path.resolve()),
                }
                continue
            if cur_branch:
                raise ValueError(
                    f"В {wt_path} открыта ветка «{cur_branch}» вместо «{branch}»."
                )
            # Detached read-only worktree -> promote cleanly onto feature branch.
            status = git_value(wt_path, "status", "--porcelain", "--untracked-files=all")
            if status:
                raise ValueError(f"В read-only worktree {wt_path} есть незакоммиченные правки:\n{status}")
            base_sha = git_value(repo_main, "rev-parse", f"refs/heads/{default_branch}")
            branch_exists = bool(git_value(repo_main, "for-each-ref", "--format=%(refname)", f"refs/heads/{branch}"))
            if branch_exists:
                raise ValueError(
                    f"Ветка {branch} уже существует в репозитории «{name}». Удали или используй её явно."
                )
            git_value(wt_path, "checkout", "-q", "-b", branch, base_sha)
            repos_state[name] = {
                "base": base_sha,
                "branch": branch,
                "default_branch": default_branch,
                "path": str(wt_path.resolve()),
            }
            continue

        branch_exists = bool(git_value(repo_main, "for-each-ref", "--format=%(refname)", f"refs/heads/{branch}"))
        if branch_exists:
            raise ValueError(
                f"Ветка {branch} уже существует в репозитории «{name}». Проверь существующие worktree."
            )
        base_sha = git_value(repo_main, "rev-parse", f"refs/heads/{default_branch}")
        git_value(repo_main, "worktree", "add", "--quiet", "-b", branch, str(wt_path), base_sha)
        repos_state[name] = {
            "base": base_sha,
            "branch": branch,
            "default_branch": default_branch,
            "path": str(wt_path.resolve()),
        }

    # Record HEADs of any untouched read-only repos mounted in repos/ for write-zone checks.
    readonly_heads = {}
    affected_set = set(affected)
    for name in cfg["repos"]:
        if name in affected_set:
            continue
        wt_path = container / name
        if wt_path.exists() and _is_git_repo(wt_path):
            readonly_heads[name] = git_value(wt_path, "rev-parse", "HEAD")

    return repos_state, readonly_heads


def remove_mounted_worktrees(root: Path, merged_repos: dict | None = None, *, delete_branches: bool = False) -> list[str]:
    """Safely remove all child git worktrees inside root/repos/ (and merged branches if requested)."""
    root = Path(root).resolve()
    cfg = load_config(root)
    container = root / cfg["repos_dir"]
    merged_repos = merged_repos or {}
    removed = []
    if not container.exists():
        return removed

    for name, info in cfg["repos"].items():
        wt_path = container / name
        if not wt_path.exists():
            continue
        repo_main = Path(info["main_path"])
        if not _is_git_repo(wt_path):
            raise ValueError(f"В {container} находится посторонняя папка {wt_path.name}. Удали её вручную.")
        status = git_value(wt_path, "status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none")
        if status:
            raise ValueError(f"Есть несохранённые изменения в {wt_path}:\n{status}")
        remaining_ignored = purge_disposable_ignored(wt_path)
        if remaining_ignored:
            raise ValueError(
                f"В worktree «{name}» ({wt_path}) есть игнорируемые файлы ({remaining_ignored[0]}). "
                "Сохрани или удали их перед очисткой. Слияние уже выполнено."
            )
        cur_branch = _worktree_branch(wt_path)
        _remove_worktree(repo_main, wt_path)
        removed.append(name)
        if delete_branches and name in merged_repos and cur_branch:
            merged_info = merged_repos[name]
            target_branch = merged_info.get("default_branch") or info["default_branch"]
            source_sha = merged_info.get("source")
            if source_sha:
                git_value(repo_main, "merge-base", "--is-ancestor", source_sha, f"refs/heads/{target_branch}")
            git_value(repo_main, "branch", "-d", cur_branch)

    # Remove empty container directory so parent repo has no leftover ignored directory.
    if container.is_dir():
        leftover = list(container.iterdir())
        if leftover:
            names = ", ".join(p.name for p in leftover[:5])
            raise ValueError(f"В {container} остались неизвестные файлы/папки: {names}. Удали их вручную.")
        container.rmdir()
    return removed


def parse_affected_repos(value: str, cfg: dict | None = None) -> list[str]:
    """Parse comma-separated repo names from spec.md field «Затронутые репозитории»."""
    parts = [part.strip().strip("`") for part in re.split(r"[,;]+", value) if part.strip()]
    if not parts:
        raise ValueError("Укажи хотя бы один репозиторий в поле «Затронутые репозитории».")
    seen = []
    for name in parts:
        _validate_repo_name(name, allow_reserved=True)
        if cfg is not None and name != WORKSPACE_REPO_NAME and name not in cfg["repos"]:
            known = ", ".join(sorted([*cfg["repos"], WORKSPACE_REPO_NAME]))
            raise ValueError(f"Репозиторий «{name}» не найден в {CONFIG_NAME}. Доступны: {known}.")
        if name not in seen:
            seen.append(name)
    return seen


def parse_repo_shas(value: str) -> dict[str, str]:
    """Parse 'repo-a:<sha>, repo-b:<sha>' into {repo: sha}."""
    entries = [part.strip().strip("`") for part in re.split(r"[,;]+", value) if part.strip()]
    if not entries:
        raise ValueError("Поле «Итоговый SHA кода» должно содержать пары repo:SHA.")
    result = {}
    for item in entries:
        if ":" not in item:
            raise ValueError(
                f"Ожидался формат «репозиторий:SHA» в «Итоговый SHA кода», получено: {item}"
            )
        name, _, sha = item.partition(":")
        name = name.strip().strip("`")
        sha = sha.strip().strip("`")
        _validate_repo_name(name, allow_reserved=True)
        if not SHA_RE.fullmatch(sha):
            raise ValueError(f"Некорректный SHA для «{name}»: {sha}")
        if name in result:
            raise ValueError(f"Дублирующийся репозиторий «{name}» в «Итоговый SHA кода».")
        result[name] = sha
    return result


def format_repo_shas(mapping: dict[str, str]) -> str:
    """Format {repo: full_sha} in canonical deterministic sorted order."""
    return ", ".join(f"{name}:{mapping[name]}" for name in sorted(mapping))


def init_workspace_file(workspace_root: Path, *, overwrite: bool = False) -> tuple[Path, dict, bool]:
    """Create an empty workspace.json container without auto-discovering services."""
    workspace_root = Path(workspace_root).resolve()
    target = config_path(workspace_root)
    if target.exists() and not overwrite:
        return target, json.loads(target.read_text(encoding="utf-8")), False
    payload = {
        "repos_dir": DEFAULT_REPOS_DIR,
        "repos": {},
    }
    target.write_text(json.dumps(payload, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    return target, payload, True


def ensure_gitignore(workspace_root: Path) -> list[str]:
    """Ensure repos/ and workspace.local.json are ignored in workspace_root/.gitignore."""
    gitignore = Path(workspace_root) / ".gitignore"
    existing = gitignore.read_text(encoding="utf-8").splitlines() if gitignore.is_file() else []
    entries = [f"{DEFAULT_REPOS_DIR}/", LOCAL_CONFIG_NAME]
    added = [entry for entry in entries if entry not in existing]
    if added:
        body = "\n".join(existing + added).lstrip("\n") + "\n"
        gitignore.write_text(body, encoding="utf-8")
    return added


def _sync_service_skills(workspace_root: Path, name: str, repo_path: Path) -> list[str]:
    """Copy service-local .agents/skills/* into workspace .agents/skills/<name>--<skill> with owner marker."""
    src_skills = repo_path / ".agents" / "skills"
    dst_root = workspace_root / ".agents" / "skills"
    wanted: dict[str, Path] = {}
    if src_skills.is_dir():
        for child in sorted(src_skills.iterdir()):
            if child.is_dir() and (child / "SKILL.md").is_file() and REPO_NAME_RE.fullmatch(child.name.lower()):
                wanted[f"{name}--{child.name}"] = child

    # Remove stale skills previously owned by this service.
    if dst_root.is_dir():
        for existing in sorted(dst_root.iterdir()):
            marker = existing / SKILL_OWNER_MARKER
            if existing.is_dir() and marker.is_file() and marker.read_text(encoding="utf-8").strip() == name:
                if existing.name not in wanted:
                    shutil.rmtree(existing)

    synced = []
    for target_name, src_dir in sorted(wanted.items()):
        dst_root.mkdir(parents=True, exist_ok=True)
        dst_dir = dst_root / target_name
        if dst_dir.exists():
            marker = dst_dir / SKILL_OWNER_MARKER
            if not (marker.is_file() and marker.read_text(encoding="utf-8").strip() == name):
                raise ValueError(f"Папка скилла {dst_dir} уже существует и не принадлежит сервису «{name}».")
            shutil.rmtree(dst_dir)
        shutil.copytree(src_dir, dst_dir, symlinks=False)
        (dst_dir / SKILL_OWNER_MARKER).write_text(f"{name}\n", encoding="utf-8")
        synced.append(target_name)
    return synced


def _remove_service_skills(workspace_root: Path, name: str) -> list[str]:
    """Remove all workspace .agents/skills/* directories owned by service `name`."""
    dst_root = workspace_root / ".agents" / "skills"
    removed = []
    if not dst_root.is_dir():
        return removed
    for existing in sorted(dst_root.iterdir()):
        marker = existing / SKILL_OWNER_MARKER
        if existing.is_dir() and marker.is_file() and marker.read_text(encoding="utf-8").strip() == name:
            shutil.rmtree(existing)
            removed.append(existing.name)
    return removed


def _inspect_service_context(repo_path: Path, info: dict) -> dict:
    """Inspect service-specific profile files, routine checks, UI kind, and compact architecture digest."""
    profile_files = [rel for rel in SERVICE_PROFILE_FILES if (repo_path / rel).is_file()]
    detected = detect_repo_kind(repo_path, info.get("kind"))
    checks = []
    gates_file = repo_path / ".orca-gates.json"
    if gates_file.is_file():
        try:
            data = json.loads(gates_file.read_text(encoding="utf-8"))
            if isinstance(data, dict) and isinstance(data.get("routine_checks"), list):
                checks = [str(c) for c in data["routine_checks"] if isinstance(c, str) and c.strip()]
        except (OSError, json.JSONDecodeError):
            checks = []
    elif info.get("routine_checks"):
        checks = [str(c) for c in info["routine_checks"] if isinstance(c, str) and c.strip()]

    digest_lines = []
    arch_file = repo_path / "ARCHITECTURE.md"
    if arch_file.is_file():
        for raw_line in arch_file.read_text(encoding="utf-8", errors="replace").splitlines():
            stripped = raw_line.strip()
            if not stripped or stripped.startswith(">") or stripped.startswith("<!--"):
                continue
            if stripped.startswith("# "):
                continue
            digest_lines.append(stripped)
            if len(digest_lines) >= 8:
                break
    return {
        "profile_files": profile_files,
        "routine_checks": checks,
        "arch_digest": digest_lines,
        **detected,
    }


def render_services_doc(workspace_root: Path) -> str | None:
    """Regenerate docs/workspace-services.md from workspace.json and registered services."""
    workspace_root = Path(workspace_root).resolve()
    doc_path = workspace_root / SERVICES_DOC
    cfg = load_config(workspace_root)
    if not cfg["repos"]:
        if doc_path.exists():
            doc_path.unlink()
        return None

    lines = [
        "# Зарегистрированные сервисы workspace",
        "",
        "<!-- Автогенерируемый файл: обновляется через install.sh --register / --sync / --unregister -->",
        "",
    ]
    for name, info in sorted(cfg["repos"].items()):
        repo_path = Path(info["main_path"])
        lines.append(f"## {name}")
        lines.append("")
        lines.append(f"- Путь — `{info['path']}`")
        lines.append(f"- Основная ветка — `{info['default_branch']}`")
        if _is_git_repo(repo_path):
            ctx = _inspect_service_context(repo_path, info)
            if ctx["is_frontend"]:
                details = ", ".join(ctx["ui_stack"]) or ("DESIGN.md" if ctx["has_design_doc"] else "задан в workspace.json")
                lines.append(f"- Тип сервиса — `frontend` ({details})")
                if not ctx["has_design_doc"]:
                    lines.append("- Дизайн-система — `DESIGN.md` отсутствует (рекомендуется `$project-init` или фиксация в первой фиче)")
                ui_skills = ["`$ui-design`", "`$de-slop`"]
                lines.append(f"- Фронтовые скиллы — {', '.join(ui_skills)}")
                if ctx["browser_tools"]:
                    lines.append(f"- Браузерные проверки — {', '.join(f'`{t}`' for t in ctx['browser_tools'])}")
            elif ctx["kind"] == "backend":
                lines.append("- Тип сервиса — `backend`")
            files_text = ", ".join(f"`{f}`" for f in ctx["profile_files"]) if ctx["profile_files"] else "нет"
            lines.append(f"- Локальные файлы сервиса — {files_text}")
            if ctx["routine_checks"]:
                checks_text = "; ".join(f"`{c}`" for c in ctx["routine_checks"])
                lines.append(f"- Быстрые проверки — {checks_text}")
            owned_skills = list_service_skills(workspace_root, name)
            if owned_skills:
                lines.append(f"- Подтянутые скиллы — {', '.join(f'`${s}`' for s in owned_skills)}")
            if ctx["arch_digest"]:
                lines.append("- Кратко из `ARCHITECTURE.md`:")
                for item in ctx["arch_digest"]:
                    lines.append(f"  - {item.lstrip('- ').lstrip('# ')}")
        else:
            lines.append(f"- Статус — репозиторий недоступен по пути `{repo_path}`")
        lines.append("")

    doc_path.parent.mkdir(parents=True, exist_ok=True)
    doc_path.write_text("\n".join(lines), encoding="utf-8")
    return SERVICES_DOC


def add_repo(
    workspace_root: Path,
    repo_path: str,
    *,
    name: str | None = None,
    default_branch: str | None = None,
    kind: str | None = None,
    with_hooks: bool = False,
) -> dict:
    """Register a repository in workspace.json, sync its skills/profile, and optionally install hooks."""
    workspace_root = Path(workspace_root).resolve()
    target = config_path(workspace_root)
    if not target.is_file():
        init_workspace_file(workspace_root)
    raw = json.loads(target.read_text(encoding="utf-8"))
    raw.setdefault("repos_dir", DEFAULT_REPOS_DIR)
    raw.setdefault("repos", {})

    resolved = Path(repo_path).expanduser().resolve()
    if not _is_git_repo(resolved):
        raise ValueError(f"Папка не является Git-репозиторием: {resolved}")
    repo_name = _validate_repo_name((name or resolved.name).lower())
    branch = (default_branch or detect_default_branch(resolved)).strip()
    validated_kind = _validate_repo_kind(kind)
    try:
        rel = os.path.relpath(resolved, workspace_root)
    except ValueError:
        rel = str(resolved)
    prev = raw["repos"].get(repo_name) if isinstance(raw["repos"].get(repo_name), dict) else {}
    entry = dict(prev)
    entry["path"] = rel
    entry["default_branch"] = branch
    if validated_kind == "auto":
        entry.pop("kind", None)
    elif validated_kind is not None:
        entry["kind"] = validated_kind

    hooks_result = None
    if with_hooks:
        from gates import install_git_guardrails
        hooks_result = install_git_guardrails(resolved, protected_branches=(branch,))
        if any(val == "installed" for val in hooks_result.values()):
            entry["hooks_managed"] = True

    raw["repos"][repo_name] = entry
    target.write_text(json.dumps(raw, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

    synced_skills = _sync_service_skills(workspace_root, repo_name, resolved)
    ctx = _inspect_service_context(resolved, entry)
    doc = render_services_doc(workspace_root)
    recommended_skills = (["ui-design", "de-slop"] if ctx["is_frontend"] else []) + synced_skills
    out = {
        "name": repo_name,
        "path": rel,
        "default_branch": branch,
        "resolved": str(resolved),
        "kind": ctx["kind"],
        "is_frontend": ctx["is_frontend"],
        "ui_stack": ctx["ui_stack"],
        "has_design_doc": ctx["has_design_doc"],
        "profile_files": ctx["profile_files"],
        "routine_checks": ctx["routine_checks"],
        "synced_skills": synced_skills,
        "recommended_skills": recommended_skills,
        "services_doc": doc,
    }
    if hooks_result is not None:
        out["hooks"] = hooks_result
    return out


def sync_workspace(workspace_root: Path) -> dict:
    """Re-sync service skills and docs/workspace-services.md for all registered repos."""
    workspace_root = Path(workspace_root).resolve()
    cfg = load_config(workspace_root)
    synced = {}
    for name, info in sorted(cfg["repos"].items()):
        repo_path = Path(info["main_path"])
        if not _is_git_repo(repo_path):
            synced[name] = {"status": "missing", "resolved": str(repo_path)}
            continue
        skills = _sync_service_skills(workspace_root, name, repo_path)
        ctx = _inspect_service_context(repo_path, info)
        synced[name] = {
            "status": "ok",
            "kind": ctx["kind"],
            "is_frontend": ctx["is_frontend"],
            "ui_stack": ctx["ui_stack"],
            "has_design_doc": ctx["has_design_doc"],
            "profile_files": ctx["profile_files"],
            "routine_checks": ctx["routine_checks"],
            "synced_skills": skills,
        }
    doc = render_services_doc(workspace_root)
    return {"services_doc": doc, "repos": synced}


def remove_repo(workspace_root: Path, name: str, *, remove_hooks: bool = False) -> dict:
    """Unregister a repository and clean up its synced skills, index entry, managed hooks, and mounted worktree."""
    workspace_root = Path(workspace_root).resolve()
    target = config_path(workspace_root)
    if not target.is_file():
        raise ValueError(f"Не найден {CONFIG_NAME}.")
    raw = json.loads(target.read_text(encoding="utf-8"))
    repos = raw.get("repos", {})
    if name not in repos:
        raise ValueError(f"Репозиторий «{name}» не найден в {CONFIG_NAME}.")
    repos_dir = _validate_repos_dir(raw.get("repos_dir", DEFAULT_REPOS_DIR))
    entry = repos.pop(name)
    raw_path = Path(entry["path"] if isinstance(entry, dict) else entry).expanduser()
    resolved = raw_path.resolve() if raw_path.is_absolute() else (workspace_root / raw_path).resolve()

    # Clean up mounted worktree inside current workspace checkout if present and clean.
    unmounted = False
    mounted_wt = workspace_root / repos_dir / name
    if mounted_wt.exists() and _is_git_repo(mounted_wt) and _is_git_repo(resolved):
        dirty = git_value(mounted_wt, "status", "--porcelain", "--untracked-files=all")
        if not dirty:
            _remove_worktree(resolved, mounted_wt)
            unmounted = True
            container = workspace_root / repos_dir
            if container.is_dir() and not any(container.iterdir()):
                container.rmdir()

    removed_skills = _remove_service_skills(workspace_root, name)

    hooks_removed = None
    should_remove_hooks = remove_hooks or (isinstance(entry, dict) and entry.get("hooks_managed") is True)
    if should_remove_hooks and _is_git_repo(resolved):
        from gates import uninstall_git_guardrails
        hooks_removed = uninstall_git_guardrails(resolved)

    target.write_text(json.dumps(raw, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    doc = render_services_doc(workspace_root)
    out = {
        "removed": name,
        "entry": entry,
        "removed_skills": removed_skills,
        "unmounted": unmounted,
        "services_doc": doc,
    }
    if hooks_removed is not None:
        out["hooks"] = hooks_removed
    return out


def _sha256_file(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _known_core_hashes(workspace_root: Path, template_root: Path | None = None) -> tuple[dict[str, set[str]], set[str]]:
    """Return ({rel_path: {known_sha256, ...}}, core_skill_names) from current & previous manifests."""
    hashes: dict[str, set[str]] = {}
    core_skills: set[str] = set()

    def record(rel: str, digest: str) -> None:
        hashes.setdefault(rel, set()).add(digest)
        if rel.startswith(".agents/skills/"):
            parts = rel.split("/")
            if len(parts) >= 3:
                core_skills.add(parts[2])

    manifests = [Path(__file__).resolve().parent / "installed-files.txt"]
    if template_root is not None:
        tpl = Path(template_root).resolve()
        manifests.append(tpl / "project/docs/agent-workflow/installed-files.txt")
        prev_file = tpl / "previous-workflow.txt"
        if prev_file.is_file():
            for line in prev_file.read_text(encoding="utf-8").splitlines():
                if " " in line:
                    digest, rel = line.split(" ", 1)
                    record(rel.strip(), digest.strip())
        tpl_agents = tpl / "project/AGENTS.md"
        if tpl_agents.is_file():
            record("AGENTS.md", _sha256_file(tpl_agents))

    ws_agents = Path(workspace_root) / "AGENTS.md"
    if ws_agents.is_file():
        record("AGENTS.md", _sha256_file(ws_agents))

    for manifest in manifests:
        if not manifest.is_file():
            continue
        record("docs/agent-workflow/installed-files.txt", _sha256_file(manifest))
        for line in manifest.read_text(encoding="utf-8").splitlines():
            if " " in line:
                digest, rel = line.split(" ", 1)
                record(rel.strip(), digest.strip())
    return hashes, core_skills


def _prune_empty_dirs(root: Path, stop_at: Path) -> None:
    cur = root
    stop_at = stop_at.resolve()
    while cur.resolve() != stop_at and cur.is_dir():
        if any(cur.iterdir()):
            break
        cur.rmdir()
        cur = cur.parent


def _has_managed_hooks(repo_path: Path) -> bool:
    common = Path(git_value(repo_path, "rev-parse", "--git-common-dir"))
    if not common.is_absolute():
        common = (repo_path / common).resolve()
    for name in ("pre-commit", "pre-push"):
        hook = common / "hooks" / name
        if hook.is_file() and "# orca-git-guardrail" in hook.read_text(errors="ignore"):
            return True
    return False


def migrate_single_repo(
    workspace_root: Path,
    source_path: str,
    *,
    name: str | None = None,
    default_branch: str | None = None,
    kind: str | None = None,
    with_hooks: bool = False,
    keep_artifacts: bool = False,
    dry_run: bool = False,
    template_root: Path | None = None,
) -> dict:
    """Migrate an existing single-repo harness checkout into a multi-repo workspace."""
    workspace_root = Path(workspace_root).resolve()
    source = Path(source_path).expanduser().resolve()
    if source == workspace_root:
        raise ValueError("Исходный репозиторий не может совпадать с папкой workspace.")
    if not _is_git_repo(source):
        raise ValueError(f"Папка не является Git-репозиторием: {source}")

    # Refuse migration if source repo has active extra worktrees or uncommitted edits.
    wt_entries = [
        block for block in git_value(source, "worktree", "list", "--porcelain", "-z").split("\0\0")
        if block.strip()
    ]
    if len(wt_entries) > 1:
        raise ValueError(
            f"В репозитории {source} есть активные git worktree ({len(wt_entries) - 1} шт.). "
            "Заверши или удали их перед миграцией."
        )
    dirty = git_value(source, "status", "--porcelain", "--untracked-files=all")
    if dirty:
        raise ValueError(
            f"В репозитории {source} есть незакоммиченные изменения. Закоммить или убери их перед миграцией:\n{dirty}"
        )

    repo_name = _validate_repo_name((name or source.name).lower())
    branch = (default_branch or detect_default_branch(source)).strip()
    known_hashes, core_skills = _known_core_hashes(workspace_root, template_root=template_root)

    # 1. Plan removal of untouched core harness files from source repo.
    to_remove: list[str] = []
    skipped_modified: list[str] = []
    kept_service_files: list[str] = []

    workflow_dir = source / "docs" / "agent-workflow"
    if workflow_dir.is_dir():
        for item in sorted(workflow_dir.rglob("*")):
            if not item.is_file():
                continue
            rel = item.relative_to(source).as_posix()
            if rel in known_hashes and _sha256_file(item) in known_hashes[rel]:
                to_remove.append(rel)
            else:
                skipped_modified.append(rel)

    skills_dir = source / ".agents" / "skills"
    if skills_dir.is_dir():
        for skill_dir in sorted(skills_dir.iterdir()):
            if not skill_dir.is_dir():
                continue
            if skill_dir.name not in core_skills:
                kept_service_files.append(skill_dir.relative_to(source).as_posix() + "/")
                continue
            for item in sorted(skill_dir.rglob("*")):
                if not item.is_file():
                    continue
                rel = item.relative_to(source).as_posix()
                if rel in known_hashes and _sha256_file(item) in known_hashes[rel]:
                    to_remove.append(rel)
                else:
                    skipped_modified.append(rel)

    agents_md = source / "AGENTS.md"
    if agents_md.is_file():
        if _sha256_file(agents_md) in known_hashes.get("AGENTS.md", set()):
            to_remove.append("AGENTS.md")
        else:
            kept_service_files.append("AGENTS.md")

    for profile in SERVICE_PROFILE_FILES:
        if profile == "AGENTS.md":
            continue
        if (source / profile).is_file():
            kept_service_files.append(profile)

    # 2. Plan transfer of docs/features/* and docs/research/* into workspace.
    artifacts_plan: list[dict] = []
    for subdir, is_dir_entry in (("docs/features", True), ("docs/research", False)):
        src_base = source / subdir
        if not src_base.is_dir():
            continue
        for entry in sorted(src_base.iterdir()):
            if entry.name.startswith("."):
                continue
            dst_name = entry.name
            dst = workspace_root / subdir / dst_name
            if dst.exists():
                dst_name = f"{repo_name}--{entry.name}"
                dst = workspace_root / subdir / dst_name
                if dst.exists():
                    raise ValueError(f"Конфликт переноса артефакта: {dst} уже существует.")
            artifacts_plan.append({
                "src": entry.relative_to(source).as_posix() + ("/" if entry.is_dir() else ""),
                "dst": f"{subdir}/{dst_name}" + ("/" if entry.is_dir() else ""),
                "src_abs": str(entry),
                "dst_abs": str(dst),
                "is_dir": entry.is_dir(),
            })

    had_managed_hooks = _has_managed_hooks(source)

    if dry_run:
        return {
            "dry_run": True,
            "name": repo_name,
            "source": str(source),
            "workspace": str(workspace_root),
            "default_branch": branch,
            "remove_from_source": to_remove,
            "skipped_modified": skipped_modified,
            "kept_in_source": sorted(set(kept_service_files)),
            "move_to_workspace": [
                {"from": a["src"], "to": a["dst"], "keep_source": keep_artifacts} for a in artifacts_plan
            ],
            "hooks_managed": with_hooks or had_managed_hooks,
        }

    # Execute transfers first so nothing is removed before workspace copy succeeds.
    moved_artifacts = []
    for item in artifacts_plan:
        src_p = Path(item["src_abs"])
        dst_p = Path(item["dst_abs"])
        dst_p.parent.mkdir(parents=True, exist_ok=True)
        if item["is_dir"]:
            shutil.copytree(src_p, dst_p)
            if not keep_artifacts:
                shutil.rmtree(src_p)
        else:
            shutil.copy2(src_p, dst_p)
            if not keep_artifacts:
                src_p.unlink()
        moved_artifacts.append({"from": item["src"], "to": item["dst"], "kept_in_source": keep_artifacts})

    # Remove verified untouched core harness files from source repo.
    for rel in to_remove:
        target_file = source / rel
        if target_file.is_file():
            target_file.unlink()
            _prune_empty_dirs(target_file.parent, source)

    for rel_dir in ("docs/features", "docs/research", "docs/agent-workflow", "docs", ".agents/skills", ".agents"):
        candidate = source / rel_dir
        if candidate.is_dir() and not any(candidate.iterdir()):
            candidate.rmdir()

    # Register migrated service in workspace (pulls custom skills + profile into docs/workspace-services.md).
    reg = add_repo(
        workspace_root,
        str(source),
        name=repo_name,
        default_branch=branch,
        kind=kind,
        with_hooks=with_hooks,
    )
    if had_managed_hooks and not with_hooks:
        cfg_file = config_path(workspace_root)
        raw = json.loads(cfg_file.read_text(encoding="utf-8"))
        if isinstance(raw.get("repos", {}).get(repo_name), dict):
            raw["repos"][repo_name]["hooks_managed"] = True
            cfg_file.write_text(json.dumps(raw, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

    return {
        "dry_run": False,
        "name": repo_name,
        "source": str(source),
        "workspace": str(workspace_root),
        "default_branch": branch,
        "removed_from_source": to_remove,
        "skipped_modified": skipped_modified,
        "kept_in_source": sorted(set(kept_service_files)),
        "moved_to_workspace": moved_artifacts,
        "registered": reg,
    }


def _resolve_root() -> Path:
    try:
        return Path(git_value(Path.cwd(), "rev-parse", "--show-toplevel")).resolve()
    except ValueError:
        return Path.cwd().resolve()


def main() -> int:
    parser = argparse.ArgumentParser(description="Manage multi-repo Orca workspace.")
    sub = parser.add_subparsers(dest="cmd", required=True)

    init_p = sub.add_parser("init", help="Create empty workspace.json and update .gitignore.")
    init_p.add_argument("target", nargs="?", default=".")
    init_p.add_argument("--overwrite", action="store_true")

    reg_p = sub.add_parser("register", aliases=["add"], help="Register a git repository in workspace.json.")
    reg_p.add_argument("path")
    reg_p.add_argument("--name")
    reg_p.add_argument("--default-branch")
    reg_p.add_argument("--kind", choices=VALID_REPO_KINDS)
    reg_p.add_argument("--with-hooks", action="store_true")

    unreg_p = sub.add_parser("unregister", aliases=["remove"], help="Unregister a repository from workspace.json.")
    unreg_p.add_argument("name")
    unreg_p.add_argument("--remove-hooks", action="store_true")

    mig_p = sub.add_parser("migrate", help="Migrate an existing single-repo harness into this workspace.")
    mig_p.add_argument("path")
    mig_p.add_argument("--name")
    mig_p.add_argument("--default-branch")
    mig_p.add_argument("--kind", choices=VALID_REPO_KINDS)
    mig_p.add_argument("--with-hooks", action="store_true")
    mig_p.add_argument("--keep-artifacts", action="store_true")
    mig_p.add_argument("--dry-run", action="store_true")
    mig_p.add_argument("--template-root")
    mig_p.add_argument("--workspace-root")

    sub.add_parser("sync", help="Re-sync service skills and docs/workspace-services.md.")
    sub.add_parser("list", help="List configured repositories and their profile/gate status.")
    sub.add_parser("status", help="Inspect git status of all registered repositories.")

    args = parser.parse_args()
    if args.cmd == "init":
        root = Path(args.target).expanduser().resolve()
        cfg_file, payload, created = init_workspace_file(root, overwrite=args.overwrite)
        ignored = ensure_gitignore(root)
        print(json.dumps({
            "config": str(cfg_file),
            "created": created,
            "repos": payload.get("repos", {}),
            "gitignore_added": ignored,
        }, ensure_ascii=False, indent=2))
        return 0

    root = _resolve_root()
    if args.cmd in ("register", "add"):
        info = add_repo(
            root,
            args.path,
            name=args.name,
            default_branch=args.default_branch,
            kind=args.kind,
            with_hooks=args.with_hooks,
        )
        print(json.dumps(info, ensure_ascii=False, indent=2))
        return 0

    if args.cmd in ("unregister", "remove"):
        print(json.dumps(remove_repo(root, args.name, remove_hooks=args.remove_hooks), ensure_ascii=False, indent=2))
        return 0

    if args.cmd == "migrate":
        ws_root = Path(args.workspace_root).expanduser().resolve() if args.workspace_root else root
        result = migrate_single_repo(
            ws_root,
            args.path,
            name=args.name,
            default_branch=args.default_branch,
            kind=args.kind,
            with_hooks=args.with_hooks,
            keep_artifacts=args.keep_artifacts,
            dry_run=args.dry_run,
            template_root=Path(args.template_root) if args.template_root else None,
        )
        print(json.dumps(result, ensure_ascii=False, indent=2))
        return 0

    if args.cmd == "sync":
        print(json.dumps(sync_workspace(root), ensure_ascii=False, indent=2))
        return 0

    cfg = load_config(root)
    rows = []
    for name, info in cfg["repos"].items():
        repo_path = Path(info["main_path"])
        exists = _is_git_repo(repo_path)
        detected = detect_repo_kind(repo_path, info.get("kind")) if exists else None
        row = {
            "name": name,
            "path": info["path"],
            "resolved": str(repo_path),
            "default_branch": info["default_branch"],
            "exists": exists,
            "kind": detected["kind"] if detected else (info.get("kind") or "service"),
            "is_frontend": detected["is_frontend"] if detected else (info.get("kind") == "frontend"),
            "ui_stack": detected["ui_stack"] if detected else [],
            "has_design_doc": detected["has_design_doc"] if detected else False,
            "has_architecture": (repo_path / "ARCHITECTURE.md").is_file() if exists else False,
            "has_gates": (
                (repo_path / ".orca-gates.json").is_file()
                or (repo_path / "docs/agent-workflow/gates.json").is_file()
                or bool(info.get("routine_checks"))
            ) if exists else False,
        }
        if args.cmd == "status" and exists:
            row["current_branch"] = _worktree_branch(repo_path) or "HEAD"
            row["clean"] = not bool(git_value(repo_path, "status", "--porcelain"))
        rows.append(row)
    print(json.dumps({"repos_dir": cfg["repos_dir"], "repos": rows}, ensure_ascii=False, indent=2))
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
