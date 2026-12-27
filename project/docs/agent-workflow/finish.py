"""Publish an accepted snapshot to local main, then retire its Orca worktree."""
import hashlib
import json
import os
import subprocess
from pathlib import Path

from feature_role import field
from feature_worktree import git_value, purge_disposable_ignored
from orca_cli import orca_executable, orca_json


def check(ok, message):
    if not ok:
        raise ValueError(message)


def clean(root, *paths):
    status = git_value(root, "status", "--porcelain", "--untracked-files=all",
                       "--ignore-submodules=none", "--", ".", *paths)
    check(not status, f"Есть несохранённые изменения в {root}:\n{status}")
    git_dir = Path(git_value(root, "rev-parse", "--absolute-git-dir"))
    for name in ("MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer"):
        check(not (git_dir / name).exists(), f"В {root} не завершена операция Git ({name}).")


def is_ancestor(root, older, newer):
    result = subprocess.run(["git", "merge-base", "--is-ancestor", older, newer],
                            cwd=root, capture_output=True, text=True, check=False)
    check(result.returncode in (0, 1), result.stderr.strip() or "Не удалось сравнить коммиты.")
    return result.returncode == 0


def merged_tree(root, target, source, *, label=None):
    """Tree that `git merge target source` would produce, computed without touching any checkout."""
    result = subprocess.run(["git", "merge-tree", "--write-tree", "--no-messages", "--name-only", target, source],
                            cwd=root, capture_output=True, text=True, check=False)
    lines = [line for line in result.stdout.splitlines() if line]
    if result.returncode == 1 and lines:
        prefix = f"[{label}] " if label else ""
        raise ValueError(prefix + "Слияние с текущей main даст конфликт в файлах: " + ", ".join(lines[1:])
                         + ". Синхронизируй ветку фичи с main через FLOW sync без правки spec.md и повторного ревью.")
    check(result.returncode == 0 and len(lines) == 1,
          result.stderr.strip() or "git merge-tree --write-tree недоступен. Нужен Git 2.38 или новее.")
    return lines[0]


def _plan_workspace(root, slug, state):
    import workspace as ws
    cfg = ws.load_config(root)
    default_branch = cfg["default_branch"]
    branch = git_value(root, "branch", "--show-current")
    main = Path(git_value(root, "worktree", "list", "--porcelain", "-z").split("\0")[0].removeprefix("worktree "))
    check(branch and branch not in ("main", default_branch) and main.resolve() != root.resolve(),
          "Завершение доступно только из отдельного worktree фичи.")
    check(git_value(main, "branch", "--show-current") == default_branch,
          f"В основном checkout workspace должна быть открыта ветка {default_branch}.")
    clean(main)
    check(git_value(root, "rev-parse", "--path-format=absolute", "--git-common-dir") ==
          git_value(main, "rev-parse", "--path-format=absolute", "--git-common-dir"),
          "Основной checkout принадлежит другому репозиторию.")
    folder = Path("docs/features") / slug
    files = {}
    for name in ("analysis", "spec", "implementation", "review", "summary"):
        relative = folder / (name + ".md")
        file = root / relative
        check(file.resolve() == file and file.is_file() and file.read_bytes().strip(), f"Проверь {relative}.")
        files[str(relative)] = hashlib.sha256(file.read_bytes()).hexdigest()
        key = "report" if name == "review" else name
        if key in ("spec", "implementation", "report"):
            check(files[str(relative)] == state[key], f"{relative} изменён после приёмки.")
    check(field(root / folder / "review.md", "Вердикт") == "принято", "Нет приёмки.")
    base = field(root / folder / "implementation.md", "Базовый SHA всей фичи")
    check(base == field(root / folder / "analysis.md", "Базовый SHA всей фичи"), "База фичи изменилась.")
    source = git_value(root, "rev-parse", "HEAD")
    target = git_value(main, "rev-parse", "HEAD")
    base = git_value(root, "rev-parse", "--verify", "--end-of-options", base + "^{commit}")
    check(is_ancestor(root, base, target),
          f"{default_branch} workspace не содержит проверенную базу фичи (история переписана).")
    check(is_ancestor(root, base, source), "Ветка workspace не продолжает проверенную базу.")
    exclusions = [":(exclude,literal)" + path for path in files]
    clean(root, *exclusions)
    repos_state = state.get("repos") or {}
    repos_end = state.get("repos_end") or {}
    check(repos_state and set(repos_state) == set(repos_end),
          "В состоянии multi-repo фичи отсутствуют проверенные SHA репозиториев.")

    if ws.WORKSPACE_REPO_NAME in repos_state:
        ws_end = git_value(root, "rev-parse", "--verify", "--end-of-options", repos_end[ws.WORKSPACE_REPO_NAME] + "^{commit}")
        check(is_ancestor(root, base, ws_end) and is_ancestor(root, ws_end, source),
              "Ветка workspace не продолжает проверенный снимок.")
        check(not git_value(root, "diff", "--name-only", ws_end, source, "--", ".", *exclusions),
              "В корне workspace код изменился после ревью.")
    else:
        check(not git_value(root, "diff", "--name-only", base, source, "--", ".", *exclusions),
              "В корне workspace есть посторонние коммиты вне артефактов фичи.")
    check(not git_value(root, "diff", "--name-only", base, target, "--", str(folder)),
          f"{default_branch} workspace изменила {folder} после старта фичи.")

    conflicts = []
    root_tree = None
    try:
        root_tree = merged_tree(root, target, source, label="workspace")
    except ValueError as err:
        conflicts.append(str(err))

    repos_plan = {}
    for name in sorted(repos_state):
        if name == ws.WORKSPACE_REPO_NAME:
            continue
        rs = repos_state[name]
        info = cfg["repos"][name]
        repo_main = Path(info["main_path"])
        repo_wt = ws.repo_worktree_path(root, cfg, name)
        repo_default = info["default_branch"]
        check(git_value(repo_main, "branch", "--show-current") == repo_default,
              f"В основном checkout «{name}» ({repo_main}) должна быть открыта ветка {repo_default}.")
        clean(repo_main)
        check(git_value(repo_wt, "branch", "--show-current") == rs["branch"],
              f"Worktree «{name}» не на ветке {rs['branch']}.")
        clean(repo_wt)
        r_source = git_value(repo_wt, "rev-parse", "HEAD")
        r_target = git_value(repo_main, "rev-parse", "HEAD")
        r_base = git_value(repo_wt, "rev-parse", "--verify", "--end-of-options", rs["base"] + "^{commit}")
        r_end = git_value(repo_wt, "rev-parse", "--verify", "--end-of-options", repos_end[name] + "^{commit}")
        check(is_ancestor(repo_wt, r_base, r_target),
              f"[{name}] Ветка {repo_default} не содержит проверенную базу фичи (история переписана).")
        check(is_ancestor(repo_wt, r_base, r_end) and r_end == r_source,
              f"[{name}] Код изменился после ревью.")
        try:
            r_tree = merged_tree(repo_wt, r_target, r_source, label=name)
        except ValueError as err:
            conflicts.append(str(err))
            continue
        repos_plan[name] = dict(
            branch=rs["branch"],
            default_branch=repo_default,
            worktree=str(repo_wt),
            main_path=str(repo_main),
            main=r_target,
            base=r_base,
            source=r_source,
            end=r_end,
            tree=r_tree,
            has_changes=not is_ancestor(repo_wt, r_source, r_target),
            main_commits=git_value(repo_wt, "log", "--oneline", "--no-decorate", f"{r_base}..{r_target}"),
            changes=git_value(repo_wt, "diff", "--stat", f"{r_target}...{r_source}"),
        )
    if conflicts:
        raise ValueError("\n".join(conflicts))

    return dict(
        workspace=True,
        branch=branch,
        default_branch=default_branch,
        worktree=str(root),
        main_path=str(main),
        main=target,
        base=base,
        source=source,
        end=state["end"],
        files=files,
        tree=root_tree,
        main_commits=git_value(root, "log", "--oneline", "--no-decorate", f"{base}..{target}"),
        changes=git_value(root, "diff", "--stat", f"{target}...{source}"),
        repos=repos_plan,
    )


def plan(root, slug, state):
    check(state.get("stage") == "accepted", "Сначала дождись приёмки Reviewer.")
    if (Path(root) / "workspace.json").is_file():
        return _plan_workspace(Path(root), slug, state)
    branch = git_value(root, "branch", "--show-current")
    main = Path(git_value(root, "worktree", "list", "--porcelain", "-z").split("\0")[0].removeprefix("worktree "))
    check(branch and branch != "main" and main.resolve() != root.resolve(),
          "Завершение доступно только из отдельного worktree фичи.")
    check(git_value(main, "branch", "--show-current") == "main", "В основном checkout должна быть открыта main.")
    clean(main)
    check(git_value(root, "rev-parse", "--path-format=absolute", "--git-common-dir") ==
          git_value(main, "rev-parse", "--path-format=absolute", "--git-common-dir"),
          "Основной checkout принадлежит другому репозиторию.")
    folder = Path("docs/features") / slug
    files = {}
    for name in ("analysis", "spec", "implementation", "review", "summary"):
        relative = folder / (name + ".md")
        file = root / relative
        check(file.resolve() == file and file.is_file() and file.read_bytes().strip(), f"Проверь {relative}.")
        files[str(relative)] = hashlib.sha256(file.read_bytes()).hexdigest()
        key = "report" if name == "review" else name
        if key in ("spec", "implementation", "report"):
            check(files[str(relative)] == state[key], f"{relative} изменён после приёмки.")
    check(field(root / folder / "review.md", "Вердикт") == "принято", "Нет приёмки.")
    base = field(root / folder / "implementation.md", "Базовый SHA всей фичи")
    check(base == field(root / folder / "analysis.md", "Базовый SHA всей фичи"), "База фичи изменилась.")
    source = git_value(root, "rev-parse", "HEAD")
    target = git_value(main, "rev-parse", "HEAD")
    end = git_value(root, "rev-parse", "--verify", "--end-of-options", state["end"] + "^{commit}")
    base = git_value(root, "rev-parse", "--verify", "--end-of-options", base + "^{commit}")
    check(is_ancestor(root, base, target),
          "main не содержит проверенную базу фичи (история переписана). Слияние через FLOW невозможно.")
    check(is_ancestor(root, base, end) and is_ancestor(root, end, source), "Ветка фичи не продолжает проверенный снимок.")
    exclusions = [":(exclude,literal)" + path for path in files]
    clean(root, *exclusions)
    check(not git_value(root, "diff", "--name-only", end, source, "--", ".", *exclusions),
          "Код изменился после ревью.")
    # Uncommitted artifacts are committed only in merge(), so main must not touch the feature folder.
    check(not git_value(root, "diff", "--name-only", base, target, "--", str(folder)),
          f"main изменила {folder} после старта фичи.")
    return dict(branch=branch, worktree=str(root), main_path=str(main), main=target, base=base,
                source=source, end=end, files=files, tree=merged_tree(root, target, source),
                main_commits=git_value(root, "log", "--oneline", "--no-decorate", f"{base}..{target}"),
                changes=git_value(root, "diff", "--stat", f"{target}...{source}"))


def fingerprint(data):
    return hashlib.sha256(json.dumps(data, sort_keys=True).encode()).hexdigest()


def _merge_single_repo(repo_main, slug, source, expected_tree, default_branch):
    try:
        git_value(repo_main, "merge", "--no-ff", "--no-overwrite-ignore",
                  "-m", f"Merge {slug} into {default_branch}", source)
    except ValueError:
        if (Path(git_value(repo_main, "rev-parse", "--absolute-git-dir")) / "MERGE_HEAD").exists():
            git_value(repo_main, "merge", "--abort")
        raise
    result = git_value(repo_main, "rev-parse", "HEAD")
    check(git_value(repo_main, "rev-parse", "HEAD^{tree}") == expected_tree,
          f"Итоговое дерево {default_branch} отличается от предпросмотра слияния. Worktree сохранён.")
    clean(repo_main)
    return result


def _sync_workspace_after_merge(main, slug):
    """Refresh docs/workspace-services.md and service skills on main after merging a multi-repo feature."""
    import workspace as ws
    ws.sync_workspace(main)
    sync_paths = [
        path for path in (ws.SERVICES_DOC, ".agents/skills")
        if (main / path).exists() or git_value(main, "ls-files", "--", path)
    ]
    if not sync_paths:
        return None, False
    dirty = git_value(main, "status", "--porcelain", "--untracked-files=all", "--", *sync_paths)
    if not dirty:
        return None, False
    git_value(main, "add", "-A", "--", *sync_paths)
    env = os.environ.copy()
    env["ORCA_ALLOW_MAIN_COMMIT"] = "1"
    proc = subprocess.run(
        ["git", "commit", "-m", f"Sync workspace services after {slug}", "--", *sync_paths],
        cwd=main,
        capture_output=True,
        text=True,
        env=env,
        check=False,
    )
    if proc.returncode != 0:
        raise ValueError(proc.stderr.strip() or proc.stdout.strip() or "Не удалось закоммитить синхронизацию workspace.")
    clean(main)
    return git_value(main, "rev-parse", "HEAD"), True


def merge(root, slug, state, expected):
    import preview
    preview.stop(Path(root), slug)
    info = plan(root, slug, state)
    check(fingerprint(info) == expected, "План изменился. Покажи новый план и запроси подтверждение.")
    main = Path(info["main_path"])
    paths = list(info["files"])
    git_value(root, "add", "--", *paths)
    if git_value(root, "diff", "--cached", "--name-only", "--", *paths):
        git_value(root, "commit", "--only", "-m", f"Record {slug} feature artifacts", "--", *paths)
    clean(root)
    current = plan(root, slug, state)
    check(all(current[key] == info[key] for key in ("branch", "main_path", "main", "end", "files")),
          "Снимок изменился во время подготовки коммита.")
    if info.get("workspace"):
        check(current["repos"] == info["repos"], "Состояние одного из репозиториев изменилось до слияния.")
        merged_repos = {}
        try:
            for name, rp in sorted(current["repos"].items()):
                repo_main = Path(rp["main_path"])
                if rp["has_changes"]:
                    commit = _merge_single_repo(
                        repo_main, slug, rp["source"], rp["tree"], rp["default_branch"]
                    )
                else:
                    commit = rp["main"]
                merged_repos[name] = dict(
                    commit=commit,
                    source=rp["source"],
                    branch=rp["branch"],
                    default_branch=rp["default_branch"],
                    worktree=rp["worktree"],
                    main_path=rp["main_path"],
                    skipped_no_changes=not rp["has_changes"],
                )
        except ValueError as err:
            done = ", ".join(sorted(merged_repos))
            note = f" Уже влиты: {done}." if done else ""
            raise ValueError(f"{err}{note}") from err
        result = _merge_single_repo(main, slug, current["source"], current["tree"], info["default_branch"])
        synced_commit, workspace_synced = _sync_workspace_after_merge(main, slug)
        if synced_commit:
            result = synced_commit
        return dict(
            commit=result,
            source=current["source"],
            branch=info["branch"],
            default_branch=info["default_branch"],
            worktree=str(root),
            workspace=True,
            workspace_synced=workspace_synced,
            repos=merged_repos,
        )

    source = current["source"]
    result = _merge_single_repo(main, slug, source, current["tree"], "main")
    return dict(commit=result, source=source, branch=info["branch"], worktree=str(root))


def cleanup(root, state, expected):
    merged = state.get("merged", {})
    check(state.get("stage") == "merged" and expected and expected == merged.get("commit"),
          "Нужен подтверждённый SHA слияния в main.")
    check(merged["worktree"] == str(root) and git_value(root, "branch", "--show-current") == merged["branch"]
          and git_value(root, "rev-parse", "HEAD") == merged["source"], "Worktree изменился после слияния.")
    default_branch = merged.get("default_branch", "main")
    git_value(root, "merge-base", "--is-ancestor", merged["source"], expected)
    git_value(root, "merge-base", "--is-ancestor", expected, f"refs/heads/{default_branch}")
    exe = orca_executable()
    wt = orca_json(exe, root, "worktree", "show", "--worktree", f"path:{root}")["worktree"]
    check(Path(wt["path"]).resolve() == root and wt["branch"].removeprefix("refs/heads/") == merged["branch"],
          "Orca показала другой worktree.")
    import preview
    preview.stop_all(Path(root))
    if merged.get("workspace") or (Path(root) / "workspace.json").is_file():
        import workspace as ws
        ws.remove_mounted_worktrees(Path(root), merged.get("repos"), delete_branches=True)
    clean(root)
    remaining_ignored = purge_disposable_ignored(root)
    check(not remaining_ignored,
          f"В worktree есть игнорируемые файлы ({remaining_ignored[0] if remaining_ignored else ''}). Сохрани их перед удалением. Слияние уже выполнено.")
    return orca_json(exe, root, "worktree", "rm", "--worktree", "id:" + wt["id"], "--delete-branch")
