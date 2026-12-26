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
            ".gitignore": "dist/\n",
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

        # Check Reviewer workspace prompt context formatting.
        prompt_ctx = roles.workspace_prompt_context(self.feature_wt, "reviewer", "search", state=self.state)
        self.assertIn("git -C repos/movie-api diff", prompt_ctx)
        self.assertIn("git -C repos/movie-web diff", prompt_ctx)
        self.assertIn("repos/<name>/AGENTS.md", prompt_ctx)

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

            # Ignored file inside child repo blocks cleanup safely!
            dist = self.feature_wt / "repos/movie-web/dist"
            dist.mkdir()
            (dist / "bundle.js").write_text("keep")
            with self.assertRaisesRegex(ValueError, "movie-web.*игнорируемые"):
                finish.cleanup(self.feature_wt, self.state, merged_commit)

            # After removing ignored file, cleanup removes child worktrees, deletes merged branches, calls Orca rm.
            (dist / "bundle.js").unlink()
            dist.rmdir()
            finish.cleanup(self.feature_wt, self.state, merged_commit)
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


if __name__ == "__main__":
    unittest.main()
