import hashlib
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "project/docs/agent-workflow"))
import flow
import finish


def git(root, *args):
    return subprocess.check_output(["git", *args], cwd=root, text=True, stderr=subprocess.PIPE).strip()


class FinishTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.main = Path(tmp.name).resolve() / "main checkout"
        self.main.mkdir()
        self.root = self.main.parent / "feature checkout"
        git(self.main, "init", "-q", "-b", "main")
        git(self.main, "config", "user.name", "Test")
        git(self.main, "config", "user.email", "test@example.com")
        git(self.main, "config", "commit.gpgsign", "false")
        (self.main / ".gitignore").write_text("cache/\ndist/\n")
        git(self.main, "add", ".gitignore")
        git(self.main, "commit", "-qm", "base")
        self.base = git(self.main, "rev-parse", "HEAD")
        git(self.main, "worktree", "add", "-qb", "feature/demo", str(self.root))
        (self.root / "code").write_text("reviewed")
        git(self.root, "add", "code")
        git(self.root, "commit", "-qm", "feature")
        self.state = dict(stage="accepted", end=git(self.root, "rev-parse", "HEAD"))
        self.folder = self.root / "docs/features/demo"
        self.folder.mkdir(parents=True)
        for name in ("analysis", "implementation", "spec", "review", "summary"):
            file = self.folder / (name + ".md")
            file.write_text(f"- Базовый SHA всей фичи — {self.base}\n- Вердикт — принято\n")
            self.state["report" if name == "review" else name] = hashlib.sha256(file.read_bytes()).hexdigest()
        self.path = flow.state_path(self.root, "demo")
        self.path.write_text(json.dumps(self.state))

    def preview(self):
        return finish.fingerprint(finish.plan(self.root, "demo", self.state))

    def act(self, action, arg):
        flow.transition(self.root, "demo", action, arg, self.state, self.path)

    def test_merge_and_cleanup(self):
        plan = self.preview()
        self.assertEqual(git(self.main, "rev-parse", "HEAD"), self.base)
        self.act("finish", plan)
        merged = git(self.main, "rev-parse", "HEAD")
        self.assertEqual(json.loads(self.path.read_text())["merged"]["commit"], merged)
        self.assertEqual((self.main / "code").read_text(), "reviewed")
        self.assertTrue((self.main / "docs/features/demo/summary.md").is_file())
        self.assertEqual(git(self.main, "status", "--porcelain"), "")
        with self.assertRaises(ValueError):
            self.act("finish", plan)
        with patch.object(finish, "orca_executable", return_value="orca"), \
             patch.object(finish, "orca_json") as orca:
            orca.return_value = {"worktree": dict(path=str(self.root), branch="feature/demo", id="wt")}
            with self.assertRaises(ValueError):
                self.act("cleanup", self.base)
            orca.assert_not_called()
            (self.root / "dist").mkdir()
            (self.root / "dist/app.js").write_text("bundle")
            (self.root / "cache").mkdir()
            (self.root / "cache/local").write_text("keep")
            with self.assertRaises(ValueError):
                self.act("cleanup", merged)
            self.assertFalse((self.root / "dist").exists())
            self.assertEqual(orca.call_count, 1)
            (self.root / "cache/local").rename(self.main.parent / "saved")
            (self.root / "dist").mkdir()
            (self.root / "dist/app.js").write_text("bundle2")
            self.act("cleanup", merged)
            self.assertFalse((self.root / "dist").exists())
            orca.assert_called_with("orca", self.root, "worktree", "rm", "--worktree", "id:wt", "--delete-branch")

    def test_stale_plan_and_dirty_checkouts(self):
        plan = self.preview()
        for root in [self.main, self.root]:
            (root / "untracked").write_text("keep")
            with self.assertRaises(ValueError):
                self.act("finish", plan)
            (root / "untracked").rename(self.main.parent / root.name.split()[0])
        (self.folder / "summary.md").write_text("new")
        with self.assertRaises(ValueError):
            self.act("finish", plan)
        self.assertEqual(git(self.main, "rev-parse", "HEAD"), self.base)
        (self.folder / "summary.md").write_text(f"- Базовый SHA всей фичи — {self.base}\n- Вердикт — принято\n")
        plan = self.preview()
        git(self.main, "commit", "--allow-empty", "-qm", "other")
        with self.assertRaisesRegex(ValueError, "План изменился"):
            self.act("finish", plan)
        self.assertEqual(self.state["stage"], "accepted")

    def commit_main(self, name, text):
        file = self.main / name
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text)
        git(self.main, "add", name)
        git(self.main, "commit", "-qm", "main " + name)

    def test_merges_into_advanced_main(self):
        self.commit_main("other", "parallel feature")
        info = finish.plan(self.root, "demo", self.state)
        self.assertIn("main other", info["main_commits"])
        self.assertIn("code", info["changes"])
        self.assertNotIn("other", info["changes"])
        self.act("finish", finish.fingerprint(info))
        self.assertEqual((self.main / "code").read_text(), "reviewed")
        self.assertEqual((self.main / "other").read_text(), "parallel feature")
        self.assertTrue((self.main / "docs/features/demo/summary.md").is_file())
        self.assertEqual(git(self.main, "status", "--porcelain"), "")
        self.assertEqual(self.state["stage"], "merged")

    def test_conflict_with_advanced_main_is_rejected(self):
        self.commit_main("code", "conflicting")
        with self.assertRaisesRegex(ValueError, "конфликт.*code.*FLOW sync"):
            self.preview()
        self.assertEqual((self.main / "code").read_text(), "conflicting")
        self.assertEqual(git(self.main, "status", "--porcelain"), "")

    def test_sync_resolves_conflict_and_returns_to_accepted_without_rereview(self):
        self.commit_main("code", "main change")
        with self.assertRaisesRegex(ValueError, "FLOW sync"):
            self.preview()

        spec = self.folder / "spec.md"
        impl = self.folder / "implementation.md"
        spec.write_text(
            "# Спецификация\n\n"
            "- Ревизия — 1\n"
            "- Состояние — согласована\n\n"
            "## Критерии приёмки\n\n"
            "- [x] Код работает\n"
        )
        impl.write_text(
            "# Реализация\n\n"
            "- Состояние — готова к ревью\n"
            "- Ревизия spec.md — 1\n"
            f"- Базовый SHA всей фичи — {self.base}\n"
            f"- Итоговый SHA кода — {self.state['end']}\n"
        )
        self.state["spec"] = hashlib.sha256(spec.read_bytes()).hexdigest()
        self.state["implementation"] = hashlib.sha256(impl.read_bytes()).hexdigest()
        self.state["rev"] = "1"
        self.path.write_text(json.dumps(self.state))

        planner_list = {"agents": [{"title": "Planner · demo", "kind": "chat",
                                    "agent": "antigravity", "orcaSessionId": "planner-1"}]}
        dispatched = {}

        real_run = subprocess.run

        def fake_run(cmd, **kwargs):
            if any("feature_role.py" in str(part) for part in cmd):
                dispatched["cmd"] = cmd
                dispatched["input"] = kwargs.get("input", "")
                return subprocess.CompletedProcess(cmd, 0)
            return real_run(cmd, **kwargs)

        with patch.object(flow, "orca_executable", return_value="orca"), \
             patch.object(flow, "orca_json", return_value=planner_list), \
             patch.object(flow.subprocess, "run", side_effect=fake_run):
            self.act("sync", None)

        self.assertEqual(self.state["stage"], "syncing")
        self.assertEqual(self.state.get("fixes", 0), 0)
        self.assertIn("git merge main", dispatched["input"])
        self.assertIn("builder", dispatched["cmd"])
        token = self.state["token"]

        # Reject done if no new commit was made.
        with self.assertRaisesRegex(ValueError, "Нет нового коммита"):
            self.act("done", token)

        # Builder merges main, resolves conflict, commits, and updates implementation.md.
        merge = subprocess.run(["git", "merge", "main"], cwd=self.root, capture_output=True, text=True)
        self.assertNotEqual(merge.returncode, 0)
        (self.root / "code").write_text("reviewed + main change")
        git(self.root, "add", "code")
        git(self.root, "commit", "-qm", "Merge main into feature/demo")
        synced_sha = git(self.root, "rev-parse", "HEAD")
        impl.write_text(
            "# Реализация\n\n"
            "- Состояние — готова к ревью\n"
            "- Ревизия spec.md — 1\n"
            f"- Базовый SHA всей фичи — {self.base}\n"
            f"- Итоговый SHA кода — {synced_sha}\n"
        )

        with patch.object(flow, "orca_executable", return_value="orca"), \
             patch.object(flow, "orca_json") as orca:
            self.act("done", token)
            self.assertIn("accepted (после синхронизации с main)", orca.call_args[0][-1])

        self.assertEqual(self.state["stage"], "accepted")
        self.assertEqual(self.state["end"], synced_sha)
        self.assertNotIn("sync_base_end", self.state)

        # Finish plan and merge now succeed cleanly without re-review.
        plan = self.preview()
        self.act("finish", plan)
        self.assertEqual(self.state["stage"], "merged")
        self.assertEqual((self.main / "code").read_text(), "reviewed + main change")

    def test_sync_requires_accepted_and_allows_retry_after_blocked(self):
        self.state["stage"] = "ready"
        self.state["spec"] = hashlib.sha256((self.folder / "spec.md").read_bytes()).hexdigest()
        with self.assertRaisesRegex(ValueError, "после приёмки"):
            self.act("sync", None)

        spec = self.folder / "spec.md"
        spec.write_text("# Спецификация\n\n- Ревизия — 1\n- Состояние — согласована\n\n## Критерии приёмки\n\n- [x] Ok\n")
        self.state["stage"] = "accepted"
        self.state["spec"] = hashlib.sha256(spec.read_bytes()).hexdigest()
        planner_list = {"agents": [{"title": "Planner · demo", "kind": "chat",
                                    "agent": "antigravity", "orcaSessionId": "planner-1"}]}
        real_run = subprocess.run

        def fake_run(cmd, **kwargs):
            if any("feature_role.py" in str(part) for part in cmd):
                return subprocess.CompletedProcess(cmd, 0)
            return real_run(cmd, **kwargs)

        with patch.object(flow, "orca_executable", return_value="orca"), \
             patch.object(flow, "orca_json", return_value=planner_list), \
             patch.object(flow.subprocess, "run", side_effect=fake_run):
            self.act("sync", None)
            self.act("blocked", self.state["token"])
            self.assertEqual(self.state["stage"], "blocked")
            self.act("sync", None)
            self.assertEqual(self.state["stage"], "syncing")

    def test_main_touching_feature_folder_is_rejected(self):
        self.commit_main("docs/features/demo/notes.md", "main")
        with self.assertRaisesRegex(ValueError, "docs/features/demo"):
            self.preview()

    def test_rewritten_main_is_rejected(self):
        git(self.main, "commit", "--amend", "-qm", "rewritten")
        with self.assertRaisesRegex(ValueError, "не содержит"):
            self.preview()

    def test_requires_acceptance_and_reviewed_code(self):
        self.state["stage"] = "ready"
        with self.assertRaises(ValueError):
            self.preview()
        self.state["stage"] = "accepted"
        (self.root / "code").write_text("unreviewed")
        git(self.root, "commit", "-qam", "extra")
        with self.assertRaisesRegex(ValueError, "Код изменился"):
            self.preview()

    def test_main_cannot_dispatch_builder(self):
        with patch.object(flow, "orca_executable") as exe, self.assertRaisesRegex(ValueError, "вне main"):
            flow.transition(self.main, "demo", "build", None, {}, self.path)
        exe.assert_not_called()

    def test_finish_needs_preview_and_matching_confirmation(self):
        with self.assertRaises(ValueError):
            self.act("finish", None)
        self.assertEqual(self.state["stage"], "accepted")
        self.assertEqual(git(self.main, "rev-parse", "HEAD"), self.base)
        self.assertEqual(git(self.root, "rev-parse", "HEAD"), self.state["end"])
