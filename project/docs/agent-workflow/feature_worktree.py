"""Create or find the shared Git worktree for an Orca feature."""

import argparse
import json
import re
import subprocess
import sys
from pathlib import Path

from orca_cli import orca_executable, orca_json


def git_value(workspace: Path, *args: str) -> str:
    result = subprocess.run(["git", *args], cwd=workspace, capture_output=True, text=True, check=False)
    if result.returncode != 0:
        raise ValueError(result.stderr.strip() or f"Git завершился с кодом {result.returncode}.")
    return result.stdout.strip()


def find_feature(executable: str, root: Path, repo: str, branch: str) -> dict:
    listing = orca_json(executable, root, "worktree", "list", "--repo", repo, "--limit", "10000")
    if listing.get("truncated"):
        raise ValueError("Orca вернула неполный список worktree проекта.")
    matches = [
        row for row in listing["worktrees"]
        if (row.get("branch") or "").removeprefix("refs/heads/") == branch
    ]
    if len(matches) > 1:
        raise ValueError(f"Orca показала несколько worktree для ветки {branch}.")
    return matches[0] if matches else {}


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("repository", type=Path, help="Checkout проекта, открытого в Orca")
    parser.add_argument("slug", help="Имя фичи, например csv-export")
    parser.add_argument("--base", help="Явная базовая ветка или SHA для нового worktree")
    parser.add_argument("--branch", help="Имя ветки согласно правилам проекта")
    parser.add_argument("--existing", action="store_true", help="Только найти ранее созданный worktree")
    parser.add_argument("--activate", action="store_true", help="Выбрать worktree в Orca")
    args = parser.parse_args()
    try:
        if not re.fullmatch(r"[a-z0-9]+(?:-[a-z0-9]+)*", args.slug):
            raise ValueError("Имя фичи должно состоять из строчных латинских букв, цифр и дефисов.")
        path = args.repository.expanduser().resolve(strict=True)
        root = Path(git_value(path, "rev-parse", "--show-toplevel")).resolve()
        branch = git_value(root, "check-ref-format", "--branch", args.branch or f"feature/{args.slug}")
        default_branch = "main"
        if (root / "workspace.json").is_file():
            import workspace as ws
            default_branch = ws.load_config(root)["default_branch"]
        if branch in ("main", default_branch):
            raise ValueError(f"Для фичи нужна отдельная ветка. В {default_branch} пишет только подтверждённый FLOW finish.")
        executable = orca_executable()
        project = orca_json(executable, root, "worktree", "show", "--worktree", f"path:{root}")["worktree"]
        repo = f"id:{project['repoId']}"
        worktree = find_feature(executable, root, repo, branch)
        created = not worktree
        if created:
            if args.existing:
                raise ValueError(f"Worktree для {branch} ещё нет.")
            if git_value(root, "for-each-ref", "--format=%(refname)", f"refs/heads/{branch}"):
                raise ValueError(f"Ветка {branch} есть в Git. Открой её worktree в Orca перед повтором.")
            create = ["worktree", "create", "--repo", repo, "--no-parent", "--name", args.slug, "--branch", branch]
            if args.base:
                base = git_value(root, "rev-parse", "--verify", "--end-of-options", f"{args.base}^{{commit}}")
                create.extend(["--base-branch", base])
            elif not git_value(root, "rev-list", "--max-count=1", "--all"):
                raise ValueError("Создай первый Git-коммит перед созданием worktree.")
            worktree = orca_json(executable, root, *create)["worktree"]
            if (worktree.get("branch") or "").removeprefix("refs/heads/") != branch:
                raise ValueError(f"Orca создала {worktree['branch']} вместо {branch}. Проверь {worktree['path']} перед повтором.")

        workspace = Path(worktree["path"]).resolve(strict=True)
        mounted_repos = None
        if (workspace / "workspace.json").is_file():
            import workspace as ws
            mounted_repos = ws.prepare_readonly(workspace)
        if args.activate:
            orca_json(executable, root, "worktree", "activate", "--worktree", f"id:{worktree['id']}")
        payload = {
            "worktree_id": worktree["id"], "worktree": str(workspace), "branch": branch,
            "head": git_value(workspace, "rev-parse", "HEAD"), "created": created,
        }
        if mounted_repos is not None:
            payload["workspace"] = True
            payload["repos"] = mounted_repos
        print(json.dumps(payload, ensure_ascii=False))
    except (KeyError, OSError, ValueError) as error:
        print(f"Не удалось подготовить worktree — {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
