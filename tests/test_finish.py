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
        (self.main / ".gitignore").write_text("cache/\n")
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
            (self.root / "cache").mkdir()
            (self.root / "cache/local").write_text("keep")
            with self.assertRaises(ValueError):
                self.act("cleanup", merged)
            self.assertEqual(orca.call_count, 1)
            (self.root / "cache/local").rename(self.main.parent / "saved")
            self.act("cleanup", merged)
            orca.assert_called_with("orca", self.root, "worktree", "rm", "--worktree", "id:wt")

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
        with self.assertRaisesRegex(ValueError, "конфликт.*code"):
            self.preview()
        self.assertEqual((self.main / "code").read_text(), "conflicting")
        self.assertEqual(git(self.main, "status", "--porcelain"), "")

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
