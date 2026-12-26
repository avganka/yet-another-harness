import hashlib
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "project/docs/agent-workflow"))
import flow
import gates
import slop_check


def git(root, *args, env=None):
    run_env = os.environ.copy()
    if env:
        run_env.update(env)
    return subprocess.check_output(
        ["git", *args], cwd=root, text=True, stderr=subprocess.PIPE, env=run_env
    ).strip()


class GateTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve() / "repo"
        self.root.mkdir()
        git(self.root, "init", "-q", "-b", "main")
        git(self.root, "config", "user.name", "Test")
        git(self.root, "config", "user.email", "test@example.com")
        git(self.root, "config", "commit.gpgsign", "false")
        (self.root / "app.py").write_text("def run():\n    return 1\n")
        git(self.root, "add", "app.py")
        git(self.root, "commit", "-qm", "base")
        self.base = git(self.root, "rev-parse", "HEAD")
        git(self.root, "checkout", "-qb", "feature/demo")
        self.folder = self.root / "docs/features/demo"
        self.folder.mkdir(parents=True)
        (self.folder / "analysis.md").write_text(f"# Анализ\n\n- Базовый SHA всей фичи — {self.base}\n")
        (self.folder / "spec.md").write_text(
            "# Спецификация\n\n- Ревизия — 1\n- Состояние — согласована\n\n"
            "## Критерии приёмки\n\n- [ ] Возвращает 2\n"
        )

    def _commit(self, rel, content, msg="change"):
        target = self.root / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content)
        git(self.root, "add", rel)
        git(self.root, "commit", "-qm", msg)
        return git(self.root, "rev-parse", "HEAD")

    def test_write_zones_builder_pass_and_fail(self):
        end = self._commit("app.py", "def run():\n    return 2\n")
        expected = {
            "docs/features/demo/analysis.md": gates.file_digest(self.folder / "analysis.md"),
            "docs/features/demo/spec.md": gates.file_digest(self.folder / "spec.md"),
        }
        # Clean builder pass
        gates.check_write_zones(self.root, "demo", "builder", self.base, end, expected_digests=expected)

        # Builder modifies analysis.md on disk -> FAIL
        (self.folder / "analysis.md").write_text("tampered\n")
        with self.assertRaisesRegex(ValueError, "analysis.md"):
            gates.check_write_zones(self.root, "demo", "builder", self.base, end, expected_digests=expected)

        # Builder commits spec.md -> FAIL
        (self.folder / "analysis.md").write_text(f"# Анализ\n\n- Базовый SHA всей фичи — {self.base}\n")
        bad_end = self._commit("docs/features/demo/spec.md", "hacked\n", "commit spec")
        with self.assertRaisesRegex(ValueError, "spec.md"):
            gates.check_write_zones(self.root, "demo", "builder", self.base, bad_end)

    def test_write_zones_reviewer_pass_and_fail(self):
        end = self._commit("app.py", "def run():\n    return 2\n")
        expected = {
            "docs/features/demo/analysis.md": gates.file_digest(self.folder / "analysis.md"),
            "docs/features/demo/spec.md": gates.file_digest(self.folder / "spec.md"),
        }
        # Reviewer writes only review.md -> PASS
        (self.folder / "review.md").write_text("# Ревью\n")
        gates.check_write_zones(self.root, "demo", "reviewer", self.base, end, expected_digests=expected)

        # Reviewer edits code file -> FAIL
        (self.root / "app.py").write_text("def run():\n    return 3\n")
        with self.assertRaisesRegex(ValueError, "app.py"):
            gates.check_write_zones(self.root, "demo", "reviewer", self.base, end, expected_digests=expected)
        git(self.root, "checkout", "--", "app.py")

        # Reviewer makes a commit -> FAIL
        self._commit("extra.py", "x = 1\n", "reviewer commit")
        with self.assertRaisesRegex(ValueError, "HEAD изменился"):
            gates.check_write_zones(self.root, "demo", "reviewer", self.base, end, expected_digests=expected)

    def test_secret_gate_duck_cases(self):
        # Clean code + .env.example and .env.prod.example -> PASS
        self._commit(".env.example", "API_KEY=replace-me\n", "env example")
        self._commit("deploy/.env.prod.example", "DB_PASS=change-me\n", "prod env example")
        end = self._commit("app.py", "def run():\n    return 2\n", "clean")
        gates.check_secrets(self.root, self.base, end)

        # Allow marker escape hatch -> PASS
        fake_key = "AKIA" + "1234567890ABCDEF"
        end_allowed = self._commit("fixture.py", f'KEY = "{fake_key}"  # gate:allow-secret\n', "fixture")
        gates.check_secrets(self.root, end, end_allowed)

        # Secret token without marker -> FAIL
        end_secret = self._commit("leak.py", f'AWS_KEY = "{fake_key}"\n', "leak")
        with self.assertRaisesRegex(ValueError, "AWS access key"):
            gates.check_secrets(self.root, end_allowed, end_secret)

        # Forbidden .env file -> FAIL
        end_env = self._commit(".env", "DB_PASS=secret\n", "add env")
        with self.assertRaisesRegex(ValueError, r"\.env"):
            gates.check_secrets(self.root, end_secret, end_env)

    def test_project_routine_gate(self):
        # No config -> PASS
        gates.check_project_gate(self.root)

        # Passing routine check -> PASS
        (self.root / ".orca-gates.json").write_text(json.dumps({"routine_checks": ["python3 -c 'print(123)'"]}))
        gates.check_project_gate(self.root)

        # Failing routine check -> FAIL
        (self.root / ".orca-gates.json").write_text(
            json.dumps({"routine_checks": ["python3 -c 'import sys; print(\"boom\"); sys.exit(1)'"]})
        )
        with self.assertRaisesRegex(ValueError, "boom"):
            gates.check_project_gate(self.root)

    def test_repeat_rejection_escalation_in_flow(self):
        end1 = self._commit("app.py", "def run():\n    return 2\n", "v1")
        impl = self.folder / "implementation.md"
        impl.write_text(
            f"# Реализация\n\n- Состояние — готова к ревью\n- Ревизия spec.md — 1\n"
            f"- Базовый SHA всей фичи — {self.base}\n- Итоговый SHA кода — {end1}\n"
        )
        spec_hash = flow.digest(self.folder / "spec.md")
        report = self.folder / "review.md"
        review_body = (
            f"# Ревью\n\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — {self.base}\n"
            f"- Итоговый SHA кода — {end1}\n- Вердикт — нужны правки\n\n"
            "## Spec\n\n"
            "- spec.md:8 — ожидается 2 → возвращается 1 в app.py:2 → не выполнено\n"
            "- Итог Spec — не выполнено\n\n"
            "## Standards\n\n"
            "- AGENTS.md → app.py:2 → замечаний нет\n"
            "- Итог Standards — ок\n"
        )
        report.write_text(review_body)
        state = {
            "stage": "reviewing",
            "fixes": 0,
            "rev": "1",
            "spec": spec_hash,
            "end": end1,
            "implementation": flow.digest(impl),
            "planner": "p1",
            "token": "tok1",
        }
        path = flow.state_path(self.root, "demo")
        path.write_text(json.dumps(state))

        with patch.object(flow, "orca_executable", return_value="orca"), \
             patch.object(flow, "orca_json") as orca:
            # First rejection -> not repeated
            flow.transition(self.root, "demo", "done", "tok1", state, path)
            self.assertFalse(state["repeated_rejection"])
            first_msg = orca.call_args[0][-1]
            self.assertNotIn("Повторный отказ", first_msg)

            # Second rejection with the same core issue -> repeated_rejection = True
            state.update(stage="reviewing", fixes=1, token="tok2")
            flow.transition(self.root, "demo", "done", "tok2", state, path)
            self.assertTrue(state["repeated_rejection"])
            second_msg = orca.call_args[0][-1]
            self.assertIn("Повторный отказ", second_msg)

            # Third rejection with a different issue -> repeated_rejection = False
            report.write_text(
                f"# Ревью\n\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — {self.base}\n"
                f"- Итоговый SHA кода — {end1}\n- Вердикт — нужны правки\n\n"
                "## Spec\n\n"
                "- spec.md:8 — ожидается 2 → возвращается 2 в app.py:2 → выполнено\n"
                "- Итог Spec — принято\n\n"
                "## Standards\n\n"
                "- CODING_STANDARDS.md → app.py:10 → нарушена валидация входных аргументов CLI\n"
                "- Итог Standards — нужны правки\n"
            )
            state.update(stage="reviewing", fixes=2, token="tok3")
            flow.transition(self.root, "demo", "done", "tok3", state, path)
            self.assertFalse(state["repeated_rejection"])

    def test_git_guardrails_block_main_commit_and_preserve_custom_hooks(self):
        # Custom hook should not be overwritten
        hooks_dir = self.root / ".git/hooks"
        custom = hooks_dir / "pre-push"
        custom.write_text("#!/usr/bin/env bash\nexit 0\n")
        res = gates.install_git_guardrails(self.root)
        self.assertEqual(res["pre-commit"], "installed")
        self.assertTrue(res["pre-push"].startswith("skipped"))

        # Feature branch commit succeeds
        self._commit("feature.txt", "ok\n", "on feature")

        # Direct commit on main is blocked
        git(self.root, "checkout", "-q", "main")
        (self.root / "direct.txt").write_text("oops\n")
        git(self.root, "add", "direct.txt")
        with self.assertRaises(subprocess.CalledProcessError):
            git(self.root, "commit", "-qm", "direct main")

        # Escape hatch allows commit when explicitly approved
        git(self.root, "commit", "-qm", "allowed main", env={"ORCA_ALLOW_MAIN_COMMIT": "1"})

    def test_record_metric_appends_jsonl(self):
        metrics_file = gates.record_metric(
            self.root, "demo", {"fixes": 2, "fallbacks": 1, "repeated_rejection": True}, "accepted"
        )
        self.assertTrue(metrics_file.is_file())
        lines = metrics_file.read_text().splitlines()
        self.assertEqual(len(lines), 1)
        data = json.loads(lines[0])
        self.assertEqual(data["slug"], "demo")
        self.assertEqual(data["event"], "accepted")
        self.assertEqual(data["fixes"], 2)
        self.assertEqual(data["fallbacks"], 1)
        self.assertTrue(data["repeated_rejection"])

    def test_slop_check_clean_vs_slop(self):
        clean = "Мы планируем открыть офис в мае.\nФункция возвращает список активных задач.\n"
        self.assertEqual(slop_check.scan_text(clean), [])

        slop = (
            "Отличный вопрос!\n"
            "В современном мире стоит отметить, что это не просто инструмент, а настоящий прорыв.\n"
            "Он обеспечивает бесшовный опыт и играет ключевую роль.\n"
        )
        findings = slop_check.scan_text(slop)
        categories = {cat for _, cat, _ in findings}
        self.assertIn("chatbot-filler", categories)
        self.assertIn("empty-intro", categories)
        self.assertIn("filler-phrase", categories)
        self.assertIn("contrast-cliche", categories)
        self.assertIn("neuro-trope", categories)
        self.assertIn("bureaucratic", categories)


if __name__ == "__main__":
    unittest.main()
