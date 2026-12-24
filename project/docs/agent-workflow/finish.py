"""Publish an accepted snapshot to local main, then retire its Orca worktree."""
import hashlib
import json
import subprocess
from pathlib import Path

from feature_role import field
from feature_worktree import git_value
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


def merged_tree(root, target, source):
    """Tree that `git merge target source` would produce, computed without touching any checkout."""
    result = subprocess.run(["git", "merge-tree", "--write-tree", "--no-messages", "--name-only", target, source],
                            cwd=root, capture_output=True, text=True, check=False)
    lines = [line for line in result.stdout.splitlines() if line]
    if result.returncode == 1 and lines:
        raise ValueError("Слияние с текущей main даст конфликт в файлах: " + ", ".join(lines[1:])
                         + ". Синхронизируй ветку фичи с main через FLOW sync без правки spec.md и повторного ревью.")
    check(result.returncode == 0 and len(lines) == 1,
          result.stderr.strip() or "git merge-tree --write-tree недоступен. Нужен Git 2.38 или новее.")
    return lines[0]


def plan(root, slug, state):
    check(state.get("stage") == "accepted", "Сначала дождись приёмки Reviewer.")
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


def merge(root, slug, state, expected):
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
    source = current["source"]
    try:
        git_value(main, "merge", "--no-ff", "--no-overwrite-ignore", "-m", f"Merge {slug} into main", source)
    except ValueError:
        if (Path(git_value(main, "rev-parse", "--absolute-git-dir")) / "MERGE_HEAD").exists():
            git_value(main, "merge", "--abort")
        raise
    result = git_value(main, "rev-parse", "HEAD")
    check(git_value(main, "rev-parse", "HEAD^{tree}") == current["tree"],
          "Итоговое дерево main отличается от предпросмотра слияния. Worktree сохранён.")
    clean(main)
    return dict(commit=result, source=source, branch=info["branch"], worktree=str(root))


def cleanup(root, state, expected):
    merged = state.get("merged", {})
    check(state.get("stage") == "merged" and expected and expected == merged.get("commit"),
          "Нужен подтверждённый SHA слияния в main.")
    check(merged["worktree"] == str(root) and git_value(root, "branch", "--show-current") == merged["branch"]
          and git_value(root, "rev-parse", "HEAD") == merged["source"], "Worktree изменился после слияния.")
    git_value(root, "merge-base", "--is-ancestor", merged["source"], expected)
    git_value(root, "merge-base", "--is-ancestor", expected, "refs/heads/main")
    exe = orca_executable()
    wt = orca_json(exe, root, "worktree", "show", "--worktree", f"path:{root}")["worktree"]
    check(Path(wt["path"]).resolve() == root and wt["branch"].removeprefix("refs/heads/") == merged["branch"],
          "Orca показала другой worktree.")
    clean(root)
    check(not git_value(root, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "--no-empty-directory"),
          "В worktree есть игнорируемые файлы. Сохрани их перед удалением. Слияние уже выполнено.")
    return orca_json(exe, root, "worktree", "rm", "--worktree", "id:" + wt["id"], "--delete-branch")
