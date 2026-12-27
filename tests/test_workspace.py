from __future__ import annotations

import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

REPO_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(REPO_ROOT / "project/docs/agent-workflow"))
import feature_role as roles
import finish
import flow
import gates
import workspace as ws


def git(root, *args, env=None):
    run_env = os.environ.copy()
    if env:
        run_env.update(env)
    return subprocess.check_output(
        ["git", *args], cwd=root, text=True, stderr=subprocess.PIPE, env=run_env
    ).strip()


def init_repo(path: Path, branch: str = "main", files: dict | None = None) -> str:
    path.mkdir(parents=True, exist_ok=True)
    git(path, "init", "-q", "-b", branch)
    git(path, "config", "user.name", "Test")
    git(path, "config", "user.email", "test@example.com")
    git(path, "config", "commit.gpgsign", "false")
    for rel, content in (files or {"README.md": f"# {path.name}\n"}).items():
        target = path / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content, encoding="utf-8")
    git(path, "add", ".")
    git(path, "commit", "-qm", "init")
    return git(path, "rev-parse", "HEAD")


class InstallAndRegistrationTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.parent = Path(tmp.name).resolve()
        self.install_sh = REPO_ROOT / "install.sh"

        # Sibling service repos on the same flat level as agent-harness.
        self.api = self.parent / "movie-api"
        self.web = self.parent / "movie-web"
        self.proxy = self.parent / "proxy"
        self.harness = self.parent / "agent-harness"

        init_repo(self.api, "main", {
            "app.py": "x = 1\n",
            "ARCHITECTURE.md": "# movie-api\n\n- Python FastAPI + Postgres\n- Port 8080\n",
            ".orca-gates.json": json.dumps({"routine_checks": ["python3 -c 'print(1)'"]}),
            ".agents/skills/db-migrate/SKILL.md": "# DB Migrate Skill\n",
        })
        init_repo(self.web, "develop", {
            "index.ts": "export const ok = true;\n",
            "DESIGN.md": "# Design Tokens\n",
        })
        init_repo(self.proxy, "master", {
            "Caddyfile": "import /etc/caddy/sites/*.caddy\n",
        })
        init_repo(self.harness, "main", {"README.md": "# harness\n"})

    def run_install(self, *args, cwd=None):
        return subprocess.run(
            ["bash", str(self.install_sh), *args],
            cwd=cwd or self.parent,
            capture_output=True,
            text=True,
            check=False,
        )

    def test_single_repo_install_does_not_create_workspace_json(self):
        res = self.run_install(str(self.api))
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertFalse((self.api / "workspace.json").exists())
        self.assertTrue((self.api / "docs/agent-workflow/flow.py").is_file())
        self.assertTrue((self.api / "docs/agent-workflow/role-orchestrator.md").is_file())
        self.assertTrue((self.api / ".agents/skills/orchestrator/SKILL.md").is_file())
        self.assertNotIn("role-orchestrator.md", res.stdout.split("Опциональные настройки")[-1])

        # Existing custom AGENTS.md without orchestrator rule gets a hint on install.
        (self.proxy / "AGENTS.md").write_text("# Custom AGENTS\n")
        res_custom = self.run_install(str(self.proxy))
        self.assertEqual(res_custom.returncode, 0, res_custom.stderr)
        self.assertIn("role-orchestrator.md", res_custom.stdout)

    def test_workspace_init_is_clean_di_container_and_register_sync_unregister(self):
        # Dry run touches nothing.
        dry = self.run_install(str(self.harness), "--workspace", "--dry-run")
        self.assertEqual(dry.returncode, 0, dry.stderr)
        self.assertIn("workspace.json", dry.stdout)
        self.assertFalse((self.harness / "workspace.json").exists())

        # Real --workspace init creates EMPTY workspace.json (no sibling auto-discovery).
        init_res = self.run_install(str(self.harness), "--workspace", "--with-hooks")
        self.assertEqual(init_res.returncode, 0, init_res.stderr)
        cfg = json.loads((self.harness / "workspace.json").read_text())
        self.assertEqual(cfg, {"repos_dir": "repos", "repos": {}})
        gi = (self.harness / ".gitignore").read_text().splitlines()
        self.assertIn("repos/", gi)
        self.assertIn("workspace.local.json", gi)
        self.assertFalse((self.harness / "docs/workspace-services.md").exists())

        # Put a custom pre-push hook in movie-web to verify it is preserved on register & unregister.
        custom_hook = self.web / ".git/hooks/pre-push"
        custom_hook.write_text("#!/usr/bin/env bash\n# user custom hook\nexit 0\n")

        # Register movie-api from parent dir using relative path ./movie-api.
        r1 = self.run_install("./agent-harness", "--register", "./movie-api", "--with-hooks", cwd=self.parent)
        self.assertEqual(r1.returncode, 0, r1.stderr)
        d1 = json.loads(r1.stdout)
        self.assertEqual(d1["path"], "../movie-api")
        self.assertEqual(d1["default_branch"], "main")
        self.assertEqual(d1["synced_skills"], ["movie-api--db-migrate"])
        self.assertTrue((self.harness / ".agents/skills/movie-api--db-migrate/SKILL.md").is_file())
        self.assertEqual(
            (self.harness / ".agents/skills/movie-api--db-migrate/.orca-workspace-owner").read_text().strip(),
            "movie-api",
        )
        doc_text = (self.harness / "docs/workspace-services.md").read_text()
        self.assertIn("## movie-api", doc_text)
        self.assertIn("Python FastAPI + Postgres", doc_text)
        self.assertIn("movie-api--db-migrate", doc_text)

        # Register movie-web from inside agent-harness using ../movie-web; custom branch 'develop' is protected.
        r2 = self.run_install("--register", "../movie-web", "--with-hooks", cwd=self.harness)
        self.assertEqual(r2.returncode, 0, r2.stderr)
        d2 = json.loads(r2.stdout)
        self.assertEqual(d2["default_branch"], "develop")
        self.assertEqual(d2["hooks"]["pre-commit"], "installed")
        self.assertTrue(d2["hooks"]["pre-push"].startswith("skipped"))

        # Direct commit on movie-web's 'develop' branch is blocked by the managed pre-commit hook!
        (self.web / "oops.txt").write_text("bad\n")
        git(self.web, "add", "oops.txt")
        with self.assertRaises(subprocess.CalledProcessError):
            git(self.web, "commit", "-qm", "direct develop")
        git(self.web, "reset", "-q", "HEAD", "oops.txt")
        (self.web / "oops.txt").unlink()

        # Add a new skill to movie-api and run --sync -> new skill pulled, old still present.
        new_skill = self.api / ".agents/skills/seed-data"
        new_skill.mkdir(parents=True)
        (new_skill / "SKILL.md").write_text("# Seed Skill\n")
        sync_res = self.run_install("--sync", cwd=self.harness)
        self.assertEqual(sync_res.returncode, 0, sync_res.stderr)
        self.assertTrue((self.harness / ".agents/skills/movie-api--seed-data/SKILL.md").is_file())

        # Remove old skill in movie-api and --sync -> stale copy cleaned up!
        (self.api / ".agents/skills/db-migrate/SKILL.md").unlink()
        (self.api / ".agents/skills/db-migrate").rmdir()
        sync_res2 = self.run_install("--sync", cwd=self.harness)
        self.assertEqual(sync_res2.returncode, 0, sync_res2.stderr)
        self.assertFalse((self.harness / ".agents/skills/movie-api--db-migrate").exists())
        self.assertTrue((self.harness / ".agents/skills/movie-api--seed-data").is_dir())

        # Unregister movie-api -> removes entry, removes its skills, removes managed hooks, keeps core skills & movie-web.
        u1 = self.run_install("--unregister", "movie-api", cwd=self.harness)
        self.assertEqual(u1.returncode, 0, u1.stderr)
        ud1 = json.loads(u1.stdout)
        self.assertEqual(ud1["removed"], "movie-api")
        self.assertEqual(ud1["removed_skills"], ["movie-api--seed-data"])
        self.assertEqual(ud1["hooks"]["pre-commit"], "removed")
        self.assertFalse((self.harness / ".agents/skills/movie-api--seed-data").exists())
        self.assertTrue((self.harness / ".agents/skills/planner/SKILL.md").is_file())
        self.assertNotIn("## movie-api", (self.harness / "docs/workspace-services.md").read_text())
        self.assertIn("## movie-web", (self.harness / "docs/workspace-services.md").read_text())

        # Unregister movie-web -> removes docs/workspace-services.md completely, preserves custom pre-push hook!
        u2 = self.run_install("--unregister", "movie-web", cwd=self.harness)
        self.assertEqual(u2.returncode, 0, u2.stderr)
        ud2 = json.loads(u2.stdout)
        self.assertEqual(ud2["hooks"]["pre-commit"], "removed")
        self.assertEqual(ud2["hooks"]["pre-push"], "skipped (custom hook)")
        self.assertTrue(custom_hook.is_file())
        self.assertFalse((self.harness / "docs/workspace-services.md").exists())
        # Every install/register/sync/unregister step auto-committed its managed files, leaving harness clean!
        self.assertEqual(git(self.harness, "status", "--porcelain"), "")

    def test_install_auto_commits_managed_files_without_touching_unrelated_changes_and_supports_no_commit(self):
        # 1. --no-commit leaves installed files uncommitted.
        res_no = self.run_install(str(self.proxy), "--no-commit")
        self.assertEqual(res_no.returncode, 0, res_no.stderr)
        self.assertIn("docs/agent-workflow/flow.py", git(self.proxy, "status", "--porcelain", "-uall"))

        # 2. Default install with --with-hooks auto-commits ONLY managed harness files,
        # preserving unrelated staged and unstaged user changes.
        (self.api / "staged.txt").write_text("keep staged\n")
        git(self.api, "add", "staged.txt")
        (self.api / "app.py").write_text("x = 2\n")

        res = self.run_install(str(self.api), "--with-hooks")
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertIn("Автокоммит —", res.stdout)
        # Managed harness files are committed in HEAD.
        committed_files = git(self.api, "show", "--name-only", "--pretty=format:", "HEAD").splitlines()
        self.assertIn("docs/agent-workflow/flow.py", committed_files)
        self.assertNotIn("staged.txt", committed_files)
        self.assertNotIn("app.py", committed_files)
        # Unrelated staged and unstaged changes remain untouched.
        status_lines = subprocess.check_output(
            ["git", "status", "--porcelain", "-uall"], cwd=self.api, text=True
        ).splitlines()
        self.assertIn("A  staged.txt", status_lines)
        self.assertIn(" M app.py", status_lines)

        # 3. Updating an existing harness with guardrail hooks active also auto-commits cleanly.
        # Simulate a previous version by writing a known previous hash from previous-workflow.txt.
        prev_lines = (REPO_ROOT / "previous-workflow.txt").read_text(encoding="utf-8").splitlines()
        # Use workspace --register + --sync with hooks active to verify auto-commit bypasses pre-commit guardrail.
        res_ws = self.run_install(str(self.harness), "--workspace", "--with-hooks")
        self.assertEqual(res_ws.returncode, 0, res_ws.stderr)
        self.assertEqual(git(self.harness, "status", "--porcelain"), "")
        self.assertTrue(prev_lines)

        res_reg = self.run_install(str(self.harness), "--register", str(self.web), "--no-commit")
        self.assertEqual(res_reg.returncode, 0, res_reg.stderr)
        self.assertIn("workspace.json", git(self.harness, "status", "--porcelain"))

        res_sync = self.run_install(str(self.harness), "--sync")
        self.assertEqual(res_sync.returncode, 0, res_sync.stderr)
        # --sync auto-commits docs/workspace-services.md (not unrelated workspace.json).
        self.assertNotIn("docs/workspace-services.md", git(self.harness, "status", "--porcelain"))
        self.assertIn("workspace.json", git(self.harness, "status", "--porcelain"))

    def test_migrate_single_repo_to_multi_repo_workspace(self):
        # Install classic single-repo harness into movie-api & movie-web first.
        res_api = self.run_install(str(self.api), "--with-hooks")
        self.assertEqual(res_api.returncode, 0, res_api.stderr)
        res_web = self.run_install(str(self.web))
        self.assertEqual(res_web.returncode, 0, res_web.stderr)

        # Customize AGENTS.md, one core file (models.md), and add feature/research artifacts in movie-api.
        (self.api / "AGENTS.md").write_text("# Custom API Agent Rules\n- Use async SQLAlchemy\n")
        (self.api / "docs/agent-workflow/models.md").write_text("# Custom model overrides\n")
        (self.api / "docs/features/auth").mkdir(parents=True)
        (self.api / "docs/features/auth/summary.md").write_text("# API Auth Summary\n")
        (self.api / "docs/research").mkdir(parents=True)
        (self.api / "docs/research/db.md").write_text("# DB Research\n")
        git(self.api, "add", ".")
        git(self.api, "commit", "-qm", "single-repo harness + artifacts", env={"ORCA_ALLOW_MAIN_COMMIT": "1"})

        # Add colliding feature slug 'auth' in movie-web (keeping default template AGENTS.md untouched).
        (self.web / "docs/features/auth").mkdir(parents=True)
        (self.web / "docs/features/auth/summary.md").write_text("# Web Auth Summary\n")
        git(self.web, "add", ".")
        git(self.web, "commit", "-qm", "web single-repo harness")

        # 1. Dry-run BEFORE agent-harness is even initialized touches nothing!
        dry = self.run_install("./agent-harness", "--migrate-from", "./movie-api", "--dry-run", cwd=self.parent)
        self.assertEqual(dry.returncode, 0, dry.stderr)
        dry_data = json.loads(dry.stdout)
        self.assertTrue(dry_data["dry_run"])
        self.assertIn("docs/agent-workflow/flow.py", dry_data["remove_from_source"])
        self.assertIn("docs/agent-workflow/models.md", dry_data["skipped_modified"])
        self.assertIn("AGENTS.md", dry_data["kept_in_source"])
        self.assertIn("ARCHITECTURE.md", dry_data["kept_in_source"])
        self.assertIn(".orca-gates.json", dry_data["kept_in_source"])
        self.assertIn(".agents/skills/db-migrate/", dry_data["kept_in_source"])
        self.assertFalse((self.harness / "workspace.json").exists())

        # 2. Active extra worktree in source repo blocks migration safely.
        extra_wt = self.parent / "api-in-flight"
        git(self.api, "worktree", "add", "-qb", "feature/wip", str(extra_wt))
        blocked = self.run_install("./agent-harness", "--migrate-from", "./movie-api", cwd=self.parent)
        self.assertNotEqual(blocked.returncode, 0)
        self.assertIn("активные git worktree", blocked.stderr)
        self.assertFalse((self.harness / "workspace.json").exists())
        git(self.api, "worktree", "remove", str(extra_wt))
        git(self.api, "branch", "-D", "feature/wip")

        # 3. Real migration auto-initializes agent-harness, moves artifacts, removes core, keeps custom files, registers!
        mig_api = self.run_install("./agent-harness", "--migrate-from", "./movie-api", cwd=self.parent)
        self.assertEqual(mig_api.returncode, 0, mig_api.stderr)
        d_api = json.loads(mig_api.stdout)
        self.assertFalse(d_api["dry_run"])
        self.assertIn("docs/agent-workflow/models.md", d_api["skipped_modified"])
        # Core removed from movie-api, custom core file & service files preserved.
        self.assertFalse((self.api / "docs/agent-workflow/flow.py").exists())
        self.assertFalse((self.api / ".agents/skills/planner").exists())
        self.assertTrue((self.api / "docs/agent-workflow/models.md").is_file())
        self.assertTrue((self.api / "AGENTS.md").is_file())
        self.assertTrue((self.api / "ARCHITECTURE.md").is_file())
        self.assertTrue((self.api / ".orca-gates.json").is_file())
        self.assertTrue((self.api / ".agents/skills/db-migrate/SKILL.md").is_file())
        # Artifacts moved to agent-harness, removed from movie-api.
        self.assertFalse((self.api / "docs/features/auth").exists())
        self.assertEqual((self.harness / "docs/features/auth/summary.md").read_text(), "# API Auth Summary\n")
        self.assertEqual((self.harness / "docs/research/db.md").read_text(), "# DB Research\n")
        # Registered & custom skill synced into workspace, hooks_managed preserved.
        self.assertTrue((self.harness / ".agents/skills/movie-api--db-migrate/SKILL.md").is_file())
        ws_cfg = json.loads((self.harness / "workspace.json").read_text())
        self.assertTrue(ws_cfg["repos"]["movie-api"]["hooks_managed"])

        # 4. Migrate second single-repo (movie-web) with colliding 'auth' slug & untouched template AGENTS.md.
        mig_web = self.run_install("./agent-harness", "--migrate-from", "./movie-web", cwd=self.parent)
        self.assertEqual(mig_web.returncode, 0, mig_web.stderr)
        # Untouched template AGENTS.md and core dir fully cleaned from movie-web.
        self.assertFalse((self.web / "AGENTS.md").exists())
        self.assertFalse((self.web / "docs").exists())
        self.assertFalse((self.web / ".agents").exists())
        self.assertTrue((self.web / "DESIGN.md").is_file())
        # Colliding feature slug moved to movie-web--auth without overwriting API's auth!
        self.assertEqual((self.harness / "docs/features/auth/summary.md").read_text(), "# API Auth Summary\n")
        self.assertEqual((self.harness / "docs/features/movie-web--auth/summary.md").read_text(), "# Web Auth Summary\n")


class MultiRepoFlowTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.parent = Path(tmp.name).resolve()
        self.api = self.parent / "movie-api"
        self.web = self.parent / "movie-web"
        self.proxy = self.parent / "proxy"
        self.harness_main = self.parent / "agent-harness"
        self.feature_wt = self.parent / "wt-search"

        self.api_base = init_repo(self.api, "main", {
            "api.py": "def search():\n    return []\n",
            "ARCHITECTURE.md": "# movie-api\n- FastAPI\n",
            ".orca-gates.json": json.dumps({"routine_checks": ["python3 -c 'import api; assert api.search() is not None'"]}),
        })
        self.web_base = init_repo(self.web, "develop", {
            "ui.txt": "v1\n",
            ".gitignore": "dist/\nnode_modules\n.env.local\n",
            ".orca-gates.json": json.dumps({"routine_checks": ["python3 -c 'print(\"web-ok\")'"]}),
        })
        self.proxy_base = init_repo(self.proxy, "master", {
            "Caddyfile": "movie.local\n",
        })
        init_repo(self.harness_main, "main", {
            ".gitignore": "repos/\nworkspace.local.json\n",
            "workspace.json": json.dumps({
                "repos_dir": "repos",
                "repos": {
                    "movie-api": {"path": "../movie-api", "default_branch": "main"},
                    "movie-web": {"path": "../movie-web", "default_branch": "develop"},
                    "proxy": {"path": "../proxy", "default_branch": "master"},
                },
            }, indent=2) + "\n",
        })
        self.harness_base = git(self.harness_main, "rev-parse", "HEAD")

        # Create Orca-like feature worktree for agent-harness and mount readonly repos.
        git(self.harness_main, "worktree", "add", "-qb", "feature/search", str(self.feature_wt))
        ws.prepare_readonly(self.feature_wt)

        self.folder = self.feature_wt / "docs/features/search"
        self.folder.mkdir(parents=True)
        (self.folder / "analysis.md").write_text(
            f"# Анализ\n\n- Базовый SHA всей фичи — {self.harness_base}\n", encoding="utf-8"
        )
        (self.folder / "spec.md").write_text(
            "# Спецификация\n\n"
            "- Ревизия — 1\n"
            "- Состояние — черновик\n"
            "- Затронутые репозитории — movie-api, movie-web\n\n"
            "## Критерии приёмки\n\n"
            "- [ ] API и Web поддерживают поиск\n",
            encoding="utf-8",
        )
        self.state = {}
        self.state_file = flow.state_path(self.feature_wt, "search")

    def _planner_list(self):
        return {"agents": [{"title": "Planner · search", "kind": "chat",
                            "agent": "antigravity", "orcaSessionId": "planner-1"}]}

    def _run_transition(self, action, arg=None):
        dispatched = {}
        real_run = subprocess.run

        def fake_run(cmd, **kwargs):
            if any("feature_role.py" in str(part) for part in cmd):
                dispatched["cmd"] = cmd
                dispatched["input"] = kwargs.get("input", "")
                return subprocess.CompletedProcess(cmd, 0)
            return real_run(cmd, **kwargs)

        with patch.object(flow, "orca_executable", return_value="orca"), \
             patch.object(flow, "orca_json", return_value=self._planner_list()) as orca, \
             patch.object(flow.subprocess, "run", side_effect=fake_run), \
             patch.object(sys, "stdout", io.StringIO()) as out:
            flow.transition(self.feature_wt, "search", action, arg, self.state, self.state_file)
        return out.getvalue(), dispatched, orca

    def _write_impl(self, api_sha, web_sha):
        (self.folder / "implementation.md").write_text(
            "# Реализация\n\n"
            "- Состояние — готова к ревью\n"
            "- Ревизия spec.md — 1\n"
            f"- Базовый SHA всей фичи — {self.harness_base}\n"
            f"- Итоговый SHA кода — movie-api:{api_sha}, movie-web:{web_sha}\n",
            encoding="utf-8",
        )

    def _write_review(self, api_sha, web_sha, verdict="принято"):
        (self.folder / "review.md").write_text(
            "# Ревью\n\n"
            "- Ревизия spec.md — 1\n"
            f"- Базовый SHA всей фичи — {self.harness_base}\n"
            f"- Итоговый SHA кода — movie-api:{api_sha}, movie-web:{web_sha}\n"
            f"- Вердикт — {verdict}\n\n"
            "## Spec\n\n"
            "- spec.md:9 — поиск работает → подтверждено тестами → выполнено\n"
            "- Итог Spec — выполнено\n\n"
            "## Standards\n\n"
            "- AGENTS.md → замечаний нет\n"
            "- Итог Standards — ок\n",
            encoding="utf-8",
        )

    def _build_to_accepted(self):
        out, _, _ = self._run_transition("proposal")
        proposal = json.loads(out)
        self.assertEqual(proposal["repos"], ["movie-api", "movie-web"])

        # Before FLOW build, zero feature branches exist in any child repo!
        for repo in (self.api, self.web, self.proxy):
            self.assertEqual(git(repo, "for-each-ref", "--format=%(refname)", "refs/heads/feature/search"), "")

        self._run_transition("build", proposal["draft"])
        self.assertEqual(self.state["stage"], "building")

        # Only affected repos got feature/search branches; proxy stays detached with no new branch.
        self.assertEqual(git(self.feature_wt / "repos/movie-api", "branch", "--show-current"), "feature/search")
        self.assertEqual(git(self.feature_wt / "repos/movie-web", "branch", "--show-current"), "feature/search")
        self.assertEqual(git(self.feature_wt / "repos/proxy", "branch", "--show-current"), "")
        self.assertEqual(git(self.proxy, "for-each-ref", "--format=%(refname)", "refs/heads/feature/search"), "")

        # Builder commits in movie-api and movie-web.
        api_wt = self.feature_wt / "repos/movie-api"
        web_wt = self.feature_wt / "repos/movie-web"
        (api_wt / "api.py").write_text("def search():\n    return ['matrix']\n")
        git(api_wt, "add", "api.py")
        git(api_wt, "commit", "-qm", "add api search")
        api_end = git(api_wt, "rev-parse", "HEAD")

        (web_wt / "ui.txt").write_text("v2 search\n")
        git(web_wt, "add", "ui.txt")
        git(web_wt, "commit", "-qm", "add web search")
        web_end = git(web_wt, "rev-parse", "HEAD")

        self._write_impl(api_end, web_end)
        self._run_transition("done", self.state["token"])
        self.assertEqual(self.state["stage"], "ready")

        # Approve & review.
        self._run_transition("approve", self.state["end"])
        self.assertEqual(self.state["stage"], "reviewing")
        self._write_review(api_end, web_end)
        self._run_transition("done", self.state["token"])
        self.assertEqual(self.state["stage"], "accepted")
        (self.folder / "summary.md").write_text("# Итог\n\nГотово.\n", encoding="utf-8")
        return api_end, web_end

    def test_full_multi_repo_lifecycle_merge_and_cleanup(self):
        api_end, web_end = self._build_to_accepted()

        # Check Reviewer workspace prompt context formatting (per-service Standards + DESIGN.md + sub-agents).
        prompt_ctx = roles.workspace_prompt_context(self.feature_wt, "reviewer", "search", state=self.state)
        self.assertIn("git -C repos/movie-api diff", prompt_ctx)
        self.assertIn("git -C repos/movie-web diff", prompt_ctx)
        self.assertIn("repos/<name>/AGENTS.md", prompt_ctx)
        self.assertIn("DESIGN.md", prompt_ctx)
        self.assertIn("CONTRIBUTING.md", prompt_ctx)
        self.assertIn("[<name>]", prompt_ctx)
        self.assertIn("по 1 субагенту `Standards`", prompt_ctx)

        # Finish plan & merge.
        plan_info = finish.plan(self.feature_wt, "search", self.state)
        self.assertTrue(plan_info["workspace"])
        self.assertEqual(sorted(plan_info["repos"]), ["movie-api", "movie-web"])
        self.assertEqual(plan_info["repos"]["movie-web"]["default_branch"], "develop")

        self._run_transition("finish", finish.fingerprint(plan_info))
        self.assertEqual(self.state["stage"], "merged")
        self.assertEqual((self.api / "api.py").read_text(), "def search():\n    return ['matrix']\n")
        self.assertEqual((self.web / "ui.txt").read_text(), "v2 search\n")
        self.assertEqual(git(self.proxy, "rev-parse", "HEAD"), self.proxy_base)
        self.assertTrue((self.harness_main / "docs/features/search/summary.md").is_file())

        merged_commit = self.state["merged"]["commit"]
        with patch.object(finish, "orca_executable", return_value="orca"), \
             patch.object(finish, "orca_json") as orca:
            orca.return_value = {"worktree": dict(path=str(self.feature_wt), branch="feature/search", id="wt-1")}

            # Disposable build artifact (dist/) is auto-cleaned, while sensitive ignored file (.env.local) blocks cleanup!
            dist = self.feature_wt / "repos/movie-web/dist"
            dist.mkdir()
            (dist / "bundle.js").write_text("disposable")
            env_local = self.feature_wt / "repos/movie-web/.env.local"
            env_local.write_text("SECRET=keep\n")
            with self.assertRaisesRegex(ValueError, "movie-web.*игнорируемые.*\\.env\\.local"):
                finish.cleanup(self.feature_wt, self.state, merged_commit)
            self.assertFalse(dist.exists())
            self.assertTrue(env_local.is_file())

            # After removing .env.local, even if dist/ and a node_modules symlink exist, cleanup succeeds
            # without deleting the symlink target.
            env_local.unlink()
            dist.mkdir()
            (dist / "bundle.js").write_text("disposable2")
            real_nm = self.parent / "shared-node-modules"
            real_nm.mkdir()
            (real_nm / "pkg.txt").write_text("keep-target")
            (self.feature_wt / "repos/movie-web/node_modules").symlink_to(real_nm)

            finish.cleanup(self.feature_wt, self.state, merged_commit)
            self.assertTrue((real_nm / "pkg.txt").is_file())
            self.assertFalse((self.feature_wt / "repos").exists())
            self.assertEqual(git(self.api, "for-each-ref", "--format=%(refname)", "refs/heads/feature/search"), "")
            self.assertEqual(git(self.web, "for-each-ref", "--format=%(refname)", "refs/heads/feature/search"), "")
            orca.assert_called_with("orca", self.feature_wt, "worktree", "rm", "--worktree", "id:wt-1", "--delete-branch")

    def test_gates_block_readonly_tamper_secrets_and_failing_service_checks(self):
        out, _, _ = self._run_transition("proposal")
        proposal = json.loads(out)
        self._run_transition("build", proposal["draft"])
        token = self.state["token"]

        api_wt = self.feature_wt / "repos/movie-api"
        web_wt = self.feature_wt / "repos/movie-web"
        proxy_wt = self.feature_wt / "repos/proxy"

        (api_wt / "api.py").write_text("def search():\n    return ['ok']\n")
        git(api_wt, "add", "api.py")
        git(api_wt, "commit", "-qm", "api ok")
        api_end = git(api_wt, "rev-parse", "HEAD")

        (web_wt / "ui.txt").write_text("v2\n")
        git(web_wt, "add", "ui.txt")
        git(web_wt, "commit", "-qm", "web ok")
        web_end = git(web_wt, "rev-parse", "HEAD")
        self._write_impl(api_end, web_end)

        # 1. Tampering with untouched read-only repo proxy -> BLOCKED.
        (proxy_wt / "Caddyfile").write_text("hacked\n")
        with self.assertRaisesRegex(ValueError, "proxy"):
            self._run_transition("done", token)
        git(proxy_wt, "checkout", "--", "Caddyfile")

        # 2. Committing .env secret in movie-api -> BLOCKED.
        (api_wt / ".env").write_text("SECRET=123\n")
        git(api_wt, "add", ".env")
        git(api_wt, "commit", "-qm", "leak env")
        bad_api = git(api_wt, "rev-parse", "HEAD")
        self._write_impl(bad_api, web_end)
        with self.assertRaisesRegex(ValueError, r"\[movie-api\].*\.env"):
            self._run_transition("done", token)
        git(api_wt, "reset", "--hard", api_end)

        # 3. Failing service .orca-gates.json in movie-web -> BLOCKED.
        (web_wt / ".orca-gates.json").write_text(json.dumps({"routine_checks": ["python3 -c 'import sys; sys.exit(1)'"]}))
        git(web_wt, "add", ".orca-gates.json")
        git(web_wt, "commit", "-qm", "break check")
        bad_web = git(web_wt, "rev-parse", "HEAD")
        self._write_impl(api_end, bad_web)
        with self.assertRaisesRegex(ValueError, r"\[movie-web\].*Гейт проекта"):
            self._run_transition("done", token)

    def test_multi_repo_conflict_blocks_all_merges_until_flow_sync(self):
        api_end, _ = self._build_to_accepted()

        # Advance movie-web's 'develop' with a conflicting edit while movie-api stays clean.
        (self.web / "ui.txt").write_text("develop change\n")
        git(self.web, "add", "ui.txt")
        git(self.web, "commit", "-qm", "develop conflict")

        with self.assertRaisesRegex(ValueError, r"\[movie-web\].*конфликт.*FLOW sync"):
            finish.plan(self.feature_wt, "search", self.state)
        # movie-api must remain completely untouched at its base!
        self.assertEqual(git(self.api, "rev-parse", "HEAD"), self.api_base)

        # Run FLOW sync -> Builder receives git merge develop command.
        _, dispatched, _ = self._run_transition("sync")
        self.assertEqual(self.state["stage"], "syncing")
        self.assertIn("git -C repos/movie-web merge develop", dispatched["input"])

        # Resolve conflict in movie-web and finish sync without re-review.
        web_wt = self.feature_wt / "repos/movie-web"
        merge_proc = subprocess.run(["git", "merge", "develop"], cwd=web_wt, capture_output=True, text=True)
        self.assertNotEqual(merge_proc.returncode, 0)
        (web_wt / "ui.txt").write_text("v2 search + develop change\n")
        git(web_wt, "add", "ui.txt")
        git(web_wt, "commit", "-qm", "merge develop into feature/search")
        synced_web = git(web_wt, "rev-parse", "HEAD")
        self._write_impl(api_end, synced_web)

        self._run_transition("done", self.state["token"])
        self.assertEqual(self.state["stage"], "accepted")

        plan_info = finish.plan(self.feature_wt, "search", self.state)
        self._run_transition("finish", finish.fingerprint(plan_info))
        self.assertEqual(self.state["stage"], "merged")
        self.assertEqual((self.api / "api.py").read_text(), "def search():\n    return ['matrix']\n")
        self.assertEqual((self.web / "ui.txt").read_text(), "v2 search + develop change\n")

    def test_workspace_local_json_overrides_default_branch_from_main_checkout(self):
        (self.harness_main / "workspace.local.json").write_text(
            json.dumps({"repos": {"proxy": {"default_branch": "custom-main"}}}),
            encoding="utf-8",
        )
        cfg = ws.load_config(self.feature_wt)
        self.assertEqual(cfg["repos"]["proxy"]["default_branch"], "custom-main")
        self.assertEqual(cfg["repos"]["movie-api"]["default_branch"], "main")

    def test_workspace_root_files_can_be_updated_when_workspace_in_affected_repos(self):
        (self.folder / "spec.md").write_text(
            "# Спецификация\n\n"
            "- Ревизия — 1\n"
            "- Состояние — черновик\n"
            "- Затронутые репозитории — movie-api, workspace\n\n"
            "## Критерии приёмки\n\n"
            "- [ ] Обновлены API и системный ARCHITECTURE.md\n",
            encoding="utf-8",
        )
        out, _, _ = self._run_transition("proposal")
        proposal = json.loads(out)
        self.assertEqual(proposal["repos"], ["movie-api", "workspace"])

        self._run_transition("build", proposal["draft"])
        self.assertEqual(self.state["stage"], "building")
        self.assertIn("workspace", self.state["repos"])
        self.assertEqual(git(self.feature_wt / "repos/movie-api", "branch", "--show-current"), "feature/search")
        # movie-web and proxy remain detached (no feature branch created).
        self.assertEqual(git(self.feature_wt / "repos/movie-web", "branch", "--show-current"), "")
        self.assertEqual(git(self.feature_wt / "repos/proxy", "branch", "--show-current"), "")

        # Builder commits in movie-api AND updates root ARCHITECTURE.md in workspace.
        api_wt = self.feature_wt / "repos/movie-api"
        (api_wt / "api.py").write_text("def search():\n    return ['v2']\n")
        git(api_wt, "add", "api.py")
        git(api_wt, "commit", "-qm", "api v2")
        api_end = git(api_wt, "rev-parse", "HEAD")

        (self.feature_wt / "ARCHITECTURE.md").write_text("# Platform\n- proxy extracted\n")
        git(self.feature_wt, "add", "ARCHITECTURE.md")
        git(self.feature_wt, "commit", "-qm", "update system architecture")
        ws_end = git(self.feature_wt, "rev-parse", "HEAD")

        (self.folder / "implementation.md").write_text(
            "# Реализация\n\n"
            "- Состояние — готова к ревью\n"
            "- Ревизия spec.md — 1\n"
            f"- Базовый SHA всей фичи — {self.harness_base}\n"
            f"- Итоговый SHA кода — movie-api:{api_end}, workspace:{ws_end}\n",
            encoding="utf-8",
        )
        self._run_transition("done", self.state["token"])
        self.assertEqual(self.state["stage"], "ready")

        # Reviewer gets diff command for root workspace alongside movie-api.
        prompt_ctx = roles.workspace_prompt_context(self.feature_wt, "reviewer", "search", state=self.state)
        self.assertIn(f"git diff {self.harness_base}..{ws_end}", prompt_ctx)
        self.assertIn("git -C repos/movie-api diff", prompt_ctx)

        self._run_transition("approve", self.state["end"])
        (self.folder / "review.md").write_text(
            "# Ревью\n\n"
            "- Ревизия spec.md — 1\n"
            f"- Базовый SHA всей фичи — {self.harness_base}\n"
            f"- Итоговый SHA кода — movie-api:{api_end}, workspace:{ws_end}\n"
            "- Вердикт — принято\n\n"
            "## Spec\n\n"
            "- spec.md:9 — API и ARCHITECTURE.md обновлены → выполнено\n"
            "- Итог Spec — выполнено\n\n"
            "## Standards\n\n"
            "- AGENTS.md → замечаний нет\n"
            "- Итог Standards — ок\n",
            encoding="utf-8",
        )
        self._run_transition("done", self.state["token"])
        self.assertEqual(self.state["stage"], "accepted")
        (self.folder / "summary.md").write_text("# Итог\n\nОбновлён API и корневой ARCHITECTURE.md.\n")

        # Finish merges both movie-api and root ARCHITECTURE.md + feature artifacts into mains!
        plan_info = finish.plan(self.feature_wt, "search", self.state)
        self.assertEqual(list(plan_info["repos"]), ["movie-api"])
        self._run_transition("finish", finish.fingerprint(plan_info))
        self.assertEqual(self.state["stage"], "merged")
        self.assertEqual((self.api / "api.py").read_text(), "def search():\n    return ['v2']\n")
        self.assertEqual((self.harness_main / "ARCHITECTURE.md").read_text(), "# Platform\n- proxy extracted\n")
        self.assertTrue((self.harness_main / "docs/features/search/summary.md").is_file())

        merged_commit = self.state["merged"]["commit"]
        with patch.object(finish, "orca_executable", return_value="orca"), \
             patch.object(finish, "orca_json") as orca:
            orca.return_value = {"worktree": dict(path=str(self.feature_wt), branch="feature/search", id="wt-1")}
            finish.cleanup(self.feature_wt, self.state, merged_commit)
            self.assertFalse((self.feature_wt / "repos").exists())
            orca.assert_called_with("orca", self.feature_wt, "worktree", "rm", "--worktree", "id:wt-1", "--delete-branch")

    def test_finish_auto_syncs_workspace_services_and_skills_with_guardrail_hooks(self):
        # Install managed guardrail hook on workspace main to ensure auto-sync commit works cleanly.
        gates.install_git_guardrails(self.harness_main, protected_branches=("main",))
        out, _, _ = self._run_transition("proposal")
        proposal = json.loads(out)
        self._run_transition("build", proposal["draft"])

        api_wt = self.feature_wt / "repos/movie-api"
        web_wt = self.feature_wt / "repos/movie-web"
        (api_wt / "ARCHITECTURE.md").write_text("# movie-api\n- FastAPI + Meilisearch v2\n", encoding="utf-8")
        (api_wt / ".agents/skills/search-reindex").mkdir(parents=True)
        (api_wt / ".agents/skills/search-reindex/SKILL.md").write_text("# Reindex Skill\n", encoding="utf-8")
        git(api_wt, "add", ".")
        git(api_wt, "commit", "-qm", "update api arch and skill")
        api_end = git(api_wt, "rev-parse", "HEAD")

        (web_wt / "DESIGN.md").write_text("# Movie Web Design\n- Dark cinema theme\n", encoding="utf-8")
        git(web_wt, "add", "DESIGN.md")
        git(web_wt, "commit", "-qm", "add web design doc")
        web_end = git(web_wt, "rev-parse", "HEAD")

        self._write_impl(api_end, web_end)
        self._run_transition("done", self.state["token"])
        self._run_transition("approve", self.state["end"])
        self._write_review(api_end, web_end)
        self._run_transition("done", self.state["token"])
        (self.folder / "summary.md").write_text("# Итог\n\nОбновлены профили сервисов.\n", encoding="utf-8")

        plan_info = finish.plan(self.feature_wt, "search", self.state)
        self._run_transition("finish", finish.fingerprint(plan_info))
        self.assertEqual(self.state["stage"], "merged")
        self.assertTrue(self.state["merged"]["workspace_synced"])

        # docs/workspace-services.md and service skill were automatically synced & committed on main!
        services_doc = (self.harness_main / "docs/workspace-services.md").read_text(encoding="utf-8")
        self.assertIn("FastAPI + Meilisearch v2", services_doc)
        self.assertIn("DESIGN.md", services_doc)
        self.assertIn("movie-api--search-reindex", services_doc)
        self.assertTrue((self.harness_main / ".agents/skills/movie-api--search-reindex/SKILL.md").is_file())
        self.assertEqual(git(self.harness_main, "status", "--porcelain"), "")

        # Cleanup succeeds with the post-sync commit SHA.
        merged_commit = self.state["merged"]["commit"]
        with patch.object(finish, "orca_executable", return_value="orca"), \
             patch.object(finish, "orca_json") as orca:
            orca.return_value = {"worktree": dict(path=str(self.feature_wt), branch="feature/search", id="wt-1")}
            finish.cleanup(self.feature_wt, self.state, merged_commit)
            self.assertFalse((self.feature_wt / "repos").exists())

    def test_frontend_autodetect_kind_override_and_role_skill_injection(self):
        with tempfile.TemporaryDirectory() as tmp:
            parent = Path(tmp).resolve()
            ws_root = parent / "agent-harness"
            api = parent / "orders-api"
            web = parent / "orders-web"
            empty_ui = parent / "admin-web"
            node_api = parent / "auth-node"

            init_repo(ws_root, "main", {"README.md": "# ws\n"})
            init_repo(api, "main", {"app.py": "x = 1\n"})
            init_repo(node_api, "main", {
                "package.json": json.dumps({"dependencies": {"express": "^4.19.0", "zod": "^3.0.0"}}),
            })
            init_repo(web, "main", {
                "package.json": json.dumps({
                    "dependencies": {"react": "^19.0.0", "react-dom": "^19.0.0"},
                    "devDependencies": {"vite": "^6.0.0", "tailwindcss": "^4.0.0", "@playwright/test": "^1.50.0"},
                }),
                "vite.config.ts": "export default {};\n",
                ".agents/skills/design-tokens/SKILL.md": "# Local Design Tokens Skill\n",
            })
            init_repo(empty_ui, "main", {"README.md": "# empty admin\n"})

            res_init = subprocess.run(
                ["bash", str(REPO_ROOT / "install.sh"), str(ws_root), "--workspace"],
                cwd=parent, capture_output=True, text=True, check=False,
            )
            self.assertEqual(res_init.returncode, 0, res_init.stderr)

            # Register backend (python + node express), frontend (autodetected), and empty frontend (--kind frontend).
            for repo_path, extra in (
                (api, []),
                (node_api, []),
                (web, []),
                (empty_ui, ["--kind", "frontend"]),
            ):
                res = subprocess.run(
                    ["bash", str(REPO_ROOT / "install.sh"), str(ws_root), "--register", str(repo_path), *extra],
                    cwd=parent, capture_output=True, text=True, check=False,
                )
                self.assertEqual(res.returncode, 0, res.stderr)

            # Verify autodetection accuracy: node express is NOT frontend; react+vite IS frontend; --kind frontend works.
            self.assertFalse(ws.detect_repo_kind(api)["is_frontend"])
            self.assertFalse(ws.detect_repo_kind(node_api)["is_frontend"])
            web_det = ws.detect_repo_kind(web)
            self.assertTrue(web_det["is_frontend"])
            self.assertIn("react", web_det["ui_stack"])
            self.assertIn("vite", web_det["ui_stack"])
            self.assertIn("tailwind", web_det["ui_stack"])
            self.assertIn("playwright", web_det["browser_tools"])
            self.assertFalse(web_det["has_design_doc"])
            # Explicit --kind backend overrides autodetect even on a React repo.
            self.assertFalse(ws.detect_repo_kind(web, "backend")["is_frontend"])

            # docs/workspace-services.md documents frontend type, missing DESIGN.md warning, UI skills & local skills.
            services_doc = (ws_root / "docs/workspace-services.md").read_text(encoding="utf-8")
            self.assertIn("Тип сервиса — `frontend` (react, tailwind, vite)", services_doc)
            self.assertIn("DESIGN.md` отсутствует", services_doc)
            self.assertIn("Фронтовые скиллы — `$ui-design`, `$de-slop`", services_doc)
            self.assertIn("$orders-web--design-tokens", services_doc)
            self.assertIn("Тип сервиса — `frontend` (задан в workspace.json)", services_doc)

            # Multi-repo Planner gets a lightweight pointer (not full ui-design body) so backend tasks stay lean.
            planner_ws = roles.workspace_prompt_context(ws_root, "planner", "ui-task")
            self.assertIn("orders-web", planner_ws)
            self.assertIn("[frontend: react, tailwind, vite; без DESIGN.md]", planner_ws)
            planner_ui = roles.frontend_prompt_context(ws_root, "planner", "ui-task", include_skills=True)
            self.assertIn("только по явному согласию пользователя", planner_ui)
            self.assertIn("orders-web--design-tokens", planner_ui)
            self.assertIn(".agents/skills/ui-design/SKILL.md", planner_ui)
            self.assertNotIn("--- ui-design/SKILL.md ---", planner_ui)
            self.assertNotIn("--- de-slop/SKILL.md ---", planner_ui)

            # Backend-only feature in Builder & Reviewer gets ZERO frontend prompt overhead.
            backend_state = {"repos": {"orders-api": {"base": "abc", "branch": "feature/api", "default_branch": "main"}}}
            self.assertEqual(roles.frontend_prompt_context(ws_root, "builder", "api-only", state=backend_state), "")
            self.assertEqual(roles.frontend_prompt_context(ws_root, "reviewer", "api-only", state=backend_state), "")

            # Frontend feature in Builder & Reviewer automatically injects ui-design (which includes UI copy rules & browser check) and local skill.
            frontend_state = {"repos": {"orders-web": {"base": "abc", "branch": "feature/ui", "default_branch": "main"}}}
            builder_ui = roles.frontend_prompt_context(ws_root, "builder", "ui-task", state=frontend_state, include_skills=True)
            self.assertIn("--- ui-design/SKILL.md ---", builder_ui)
            self.assertNotIn("--- de-slop/SKILL.md ---", builder_ui)
            self.assertIn("orders-web--design-tokens", builder_ui)
            self.assertIn("orca browser", builder_ui)
            # Reused chat flag skips repeating full skill bodies.
            builder_ui_reused = roles.frontend_prompt_context(
                ws_root, "builder", "ui-task", state=frontend_state, include_skills=False
            )
            self.assertNotIn("--- ui-design/SKILL.md ---", builder_ui_reused)
            self.assertIn("orders-web--design-tokens", builder_ui_reused)

            reviewer_ui = roles.frontend_prompt_context(ws_root, "reviewer", "ui-task", state=frontend_state, include_skills=True)
            self.assertIn("--- ui-design/SKILL.md ---", reviewer_ui)
            self.assertNotIn("--- de-slop/SKILL.md ---", reviewer_ui)
            self.assertIn("Critique & Audit", reviewer_ui)

            # Single-repo frontend detection injects ui-design & custom local skills automatically for Planner/Builder.
            single_planner_ui = roles.frontend_prompt_context(web, "planner", "single-ui", include_skills=True)
            self.assertIn("--- ui-design/SKILL.md ---", single_planner_ui)
            single_ui = roles.frontend_prompt_context(web, "builder", "single-ui", include_skills=True)
            self.assertIn("Репозиторий распознан как фронтенд", single_ui)
            self.assertIn("design-tokens", single_ui)
            self.assertIn("--- ui-design/SKILL.md ---", single_ui)
            self.assertEqual(roles.frontend_prompt_context(api, "builder", "single-api", include_skills=True), "")

    def test_frontend_preview_lifecycle_opens_orca_browser_and_cleans_up_on_finish(self):
        import preview

        # Add index.html + package.json (with node_modules in main checkout) to movie-web so preview tests symlink & server.
        (self.web / "index.html").write_text("<h1>Movie Web</h1>\n", encoding="utf-8")
        (self.web / ".gitignore").write_text("node_modules/\n", encoding="utf-8")
        (self.web / "package.json").write_text(json.dumps({"name": "movie-web"}), encoding="utf-8")
        (self.web / ".orca-gates.json").write_text(json.dumps({
            "routine_checks": ["python3 -c 'print(1)'"],
            "preview_command": f"{sys.executable} -m http.server {{port}} --bind 127.0.0.1",
        }), encoding="utf-8")
        git(self.web, "add", ".")
        git(self.web, "commit", "-qm", "add web preview fixture")
        # Create ignored node_modules in main checkout (not committed) to verify temporary symlink + cleanup.
        (self.web / "node_modules").mkdir()
        (self.web / "node_modules/pkg.txt").write_text("installed\n", encoding="utf-8")

        # Refresh spec & build feature worktrees.
        out, _, _ = self._run_transition("proposal")
        proposal = json.loads(out)
        self._run_transition("build", proposal["draft"])

        api_wt = self.feature_wt / "repos/movie-api"
        web_wt = self.feature_wt / "repos/movie-web"
        (api_wt / "api.py").write_text("def search():\n    return ['preview-ok']\n", encoding="utf-8")
        git(api_wt, "add", "api.py")
        git(api_wt, "commit", "-qm", "api change")
        api_end = git(api_wt, "rev-parse", "HEAD")

        (web_wt / "index.html").write_text("<h1>Movie Web v2</h1>\n", encoding="utf-8")
        git(web_wt, "add", "index.html")
        git(web_wt, "commit", "-qm", "web change")
        web_end = git(web_wt, "rev-parse", "HEAD")

        self._write_impl(api_end, web_end)
        self._run_transition("done", self.state["token"])
        self.assertEqual(self.state["stage"], "ready")

        orca_calls = []

        def fake_orca(_exe, _root, *parts):
            orca_calls.append(parts)
            if parts[:2] == ("worktree", "show"):
                return {"worktree": dict(path=str(self.feature_wt), branch="feature/search", id="wt-1")}
            if parts[:3] == ("browser", "tab", "create"):
                return {"browserPageId": "page-42"}
            if parts[:2] == ("browser", "goto"):
                return {"ok": True}
            return {}

        try:
            # 1. Start preview on `ready` stage via FLOW preview.
            with patch.object(preview, "orca_executable", return_value="orca"), \
                 patch.object(preview, "orca_json", side_effect=fake_orca):
                out, _, _ = self._run_transition("preview")
            started = json.loads(out)
            self.assertIn("movie-web", started["previews"])
            self.assertNotIn("movie-api", started["previews"])
            web_prev = started["previews"]["movie-web"]
            self.assertFalse(web_prev["reused"])
            self.assertTrue(web_prev["browser_opened"])
            self.assertEqual(web_prev["browser_page_id"], "page-42")
            self.assertTrue(web_prev["symlinked_node_modules"])
            self.assertTrue((web_wt / "node_modules").is_symlink())
            self.assertIn(("browser", "tab", "create", "--url", web_prev["url"], "--worktree", "id:wt-1"), orca_calls)

            # 2. FLOW status reports active preview; second FLOW preview reuses server & navigates existing tab.
            out, _, _ = self._run_transition("status")
            st = json.loads(out)
            self.assertEqual(st["preview"]["movie-web"]["url"], web_prev["url"])

            with patch.object(preview, "orca_executable", return_value="orca"), \
                 patch.object(preview, "orca_json", side_effect=fake_orca):
                out, _, _ = self._run_transition("preview")
            reused = json.loads(out)["previews"]["movie-web"]
            self.assertTrue(reused["reused"])
            self.assertEqual(reused["pid"], web_prev["pid"])
            self.assertIn(
                ("browser", "goto", "--page", "page-42", "--url", web_prev["url"], "--worktree", "id:wt-1"),
                orca_calls,
            )

            # 3. Approve auto-stops the `ready` preview, Reviewer accepts, then preview on `accepted` before merge!
            self._run_transition("approve", self.state["end"])
            self.assertFalse(preview._pid_alive(web_prev["pid"]))
            self.assertFalse((web_wt / "node_modules").exists())
            self._write_review(api_end, web_end)
            self._run_transition("done", self.state["token"])
            self.assertEqual(self.state["stage"], "accepted")
            (self.folder / "summary.md").write_text("# Итог\n\nПроверено в браузере.\n", encoding="utf-8")

            plan_info = finish.plan(self.feature_wt, "search", self.state)

            # Open preview on `accepted` stage right before deciding to merge.
            with patch.object(preview, "orca_executable", return_value="orca"), \
                 patch.object(preview, "orca_json", side_effect=fake_orca):
                out, _, _ = self._run_transition("preview")
            accepted_prev = json.loads(out)["previews"]["movie-web"]
            self.assertTrue(preview._pid_alive(accepted_prev["pid"]))
            self.assertTrue((web_wt / "node_modules").is_symlink())

            # Finish auto-stops preview & removes temp symlink before merging and cleanup!
            self._run_transition("finish", finish.fingerprint(plan_info))
            self.assertEqual(self.state["stage"], "merged")
            self.assertFalse(preview._pid_alive(accepted_prev["pid"]))
            self.assertFalse((web_wt / "node_modules").exists())

            merged_commit = self.state["merged"]["commit"]
            with patch.object(finish, "orca_executable", return_value="orca"), \
                 patch.object(finish, "orca_json") as orca:
                orca.return_value = {"worktree": dict(path=str(self.feature_wt), branch="feature/search", id="wt-1")}
                finish.cleanup(self.feature_wt, self.state, merged_commit)
                self.assertFalse((self.feature_wt / "repos").exists())
                orca.assert_called_with("orca", self.feature_wt, "worktree", "rm", "--worktree", "id:wt-1", "--delete-branch")
        finally:
            preview.stop_all(self.feature_wt)


if __name__ == "__main__":
    unittest.main()
