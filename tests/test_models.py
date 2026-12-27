import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "project/docs/agent-workflow"))
import feature_role as roles
import flow
import planner_question


def chat(role):
    return dict(title=f"{role.title()} · demo", agent="antigravity" if role != "planner" else "opencode",
                model="changed-model", kind="chat", orcaSessionId=role, worktreeId="wt")


class ModelTests(unittest.TestCase):
    def test_existing_sessions_keep_selected_model(self):
        for role, stage in (("planner", "new"), ("builder", "fixing"), ("reviewer", "reviewing")):
            with self.subTest(role=role), tempfile.TemporaryDirectory() as root:
                info = dict(worktree=root, worktree_id="wt", head="abc", branch="demo")
                state = Path(root) / "state.json"
                spec = Path(root) / "docs/features/demo/spec.md"
                spec.parent.mkdir(parents=True)
                spec.write_text("Наша спецификация\n## Критерии приёмки\n- [ ] Экспорт CSV")
                state.write_text(json.dumps(dict(stage=stage, token="dispatch", spec=flow.digest(spec))))
                with patch.object(sys, "argv", ["role", role, "demo", "--dispatch", "dispatch"]), \
                     patch.object(sys, "stdin", io.StringIO("task")), \
                     patch.object(sys, "stdout", io.StringIO()) as output, \
                     patch.object(flow, "state_path", return_value=state), \
                     patch.object(roles.subprocess, "run", return_value=roles.subprocess.CompletedProcess(
                         [], 0, stdout=json.dumps(info))), \
                     patch.object(roles, "git_value", return_value="demo"), \
                     patch.object(roles, "snapshot", return_value=""), \
                     patch.object(roles, "orca_executable", return_value="orca"), \
                     patch.object(roles, "orca_json", return_value={"agents": [chat(role)]}) as call:
                    self.assertEqual(roles.main(), 0)
                    prompt = call.call_args.args[-1]
                    self.assertNotIn(roles.instructions(role, "demo"), prompt)
                    if role == "reviewer":
                        self.assertIn(spec.read_text(), prompt)
                        self.assertIn("- spec.md:3 — ", prompt)
                        self.assertNotIn((roles.HERE / "code-review.md").read_text(), prompt)
                    self.assertIsNone(json.loads(output.getvalue())["requested_model"])
                    sent = [c.args[2:4] for c in call.call_args_list]
                    self.assertEqual(sent.count(("agent", "send")), 1)
                    self.assertNotIn(("agent", "launch"), sent)
                    self.assertEqual(call.call_args.args[2:6], ("agent", "send", "orca_session_id:" + role, "--text"))

    def test_recheck_skips_unchanged_spec_body_and_includes_fix_delta(self):
        with tempfile.TemporaryDirectory() as root:
            info = dict(worktree=root, worktree_id="wt", head="2222222", branch="demo")
            state_file = Path(root) / "state.json"
            spec = Path(root) / "docs/features/demo/spec.md"
            spec.parent.mkdir(parents=True)
            spec.write_text("Уникальный текст спецификации\n## Критерии приёмки\n- [ ] Экспорт CSV")
            spec_hash = flow.digest(spec)
            state_file.write_text(json.dumps(dict(
                stage="reviewing", token="dispatch", spec=spec_hash,
                reviewed_spec=spec_hash, prev_end="1111111", end="2222222",
            )))
            with patch.object(sys, "argv", ["role", "reviewer", "demo", "--dispatch", "dispatch"]), \
                 patch.object(sys, "stdin", io.StringIO("task")), \
                 patch.object(sys, "stdout", io.StringIO()), \
                 patch.object(flow, "state_path", return_value=state_file), \
                 patch.object(roles.subprocess, "run", return_value=roles.subprocess.CompletedProcess(
                     [], 0, stdout=json.dumps(info))), \
                 patch.object(roles, "git_value", return_value="demo"), \
                 patch.object(roles, "snapshot", return_value="Диапазон 0000000..2222222."), \
                 patch.object(roles, "orca_executable", return_value="orca"), \
                 patch.object(roles, "orca_json", return_value={"agents": [chat("reviewer")]}) as call:
                self.assertEqual(roles.main(), 0)
                prompt = call.call_args.args[-1]
                self.assertNotIn("Уникальный текст спецификации", prompt)
                self.assertIn("- spec.md:3 — ", prompt)
                self.assertIn("1111111..2222222", prompt)
                self.assertNotIn((roles.HERE / "code-review.md").read_text(), prompt)

    def test_flow_accepts_planner_after_provider_change(self):
        with tempfile.TemporaryDirectory() as tmp, \
             patch.dict(roles.MODELS, planner=("codex", "default", None)), \
             patch.object(flow, "orca_executable", return_value="orca"), \
             patch.object(flow, "orca_json", return_value={"agents": [chat("planner")]}), \
             patch.object(flow, "git_value", return_value="demo"), \
             patch.object(flow.subprocess, "run") as run:
            root = Path(tmp)
            folder = root / "docs/features/demo"
            folder.mkdir(parents=True)
            (folder / "spec.md").write_text("- Ревизия — 1\n- Состояние — согласована\n## Критерии приёмки\n- [ ] A\n")
            state = {}
            flow.transition(root, "demo", "build", None, state, root / "state.json")
            self.assertEqual(state["planner"], "planner")
            self.assertEqual(state["stage"], "building")
            self.assertIn("builder", run.call_args.args[0])
            self.assertIn("локальные коммиты реализации и исправлений в ветке demo", run.call_args.kwargs["input"])

    def test_reject_ambiguous_or_invalid_chat(self):
        original = chat("builder")
        for listing in [{"agents": [original] * 2}, {"agents": [], "truncated": True}] + [
                {"agents": [dict(original, **change)]} for change in
                (dict(agent=""), dict(kind="terminal"), dict(orcaSessionId=""), dict(worktreeId="other"))]:
            with self.subTest(listing=listing), self.assertRaises(ValueError):
                roles.role_chat(listing, "builder", "demo", "wt")


NOW = 1_800_000_000_000
FUTURE = NOW + 3_600_000


def window(used, resets=FUTURE):
    return {"usedPercent": used, "resetsAt": resets}


LIMITS = {
    "codex": {"status": "ok", "session": window(100), "weekly": window(66)},
    "opencodeGo": {"status": "ok", "session": window(0), "weekly": window(100)},
    "antigravity": {"status": "ok", "session": window(74), "buckets": [
        dict(id="gemini-5h", **window(99)), dict(id="gemini-weekly", **window(38)),
        dict(id="3p-5h", **window(0)), dict(id="3p-weekly", **window(0))]},
}


class QuotaTests(unittest.TestCase):
    def test_quota_usage_per_provider_and_bucket(self):
        self.assertTrue(roles.quota_usage("codex", "gpt-6.2-sol", LIMITS, NOW)[0])
        self.assertTrue(roles.quota_usage("opencode", "opencode-go/glm-5.4", LIMITS, NOW)[0])
        self.assertEqual(roles.quota_usage("antigravity", "gemini-4-neon", LIMITS, NOW)[1], 99)
        self.assertEqual(roles.quota_usage("antigravity", "claude-sonnet-5-5", LIMITS, NOW)[1], 0)
        self.assertEqual(roles.quota_usage("opencode", "mychatgpt/gpt-6-sol", LIMITS, NOW), (False, 0.0, ""))
        expired = {"codex": {"status": "ok", "session": window(100, NOW - 1)}}
        self.assertEqual(roles.quota_usage("codex", "gpt-6.2-sol", expired, NOW)[1], 0)
        missing = {"codex": {"status": "unavailable", "error": "Not signed in"}}
        self.assertTrue(roles.quota_usage("codex", "gpt-6.2-sol", missing, NOW)[0])

    def test_select_skips_exhausted_and_near_limit_goes_last(self):
        order = roles.select_candidates("builder", {"codex", "antigravity", "opencode"}, LIMITS, now_ms=NOW)
        self.assertEqual([m for _, m, _ in order], ["claude-sonnet-5-5", "gemini-4-neon"])
        order = roles.select_candidates("builder", {"opencode"}, {}, now_ms=NOW)
        self.assertEqual(order, [("opencode", "opencode-go/glm-5.4", None)])
        with self.assertRaises(roles.ChatSelectionError):
            roles.select_candidates("reviewer", {"codex", "opencode"}, LIMITS, now_ms=NOW)

    def run_role(self, role, agents, limits, argv=(), launch_fails=0):
        info = dict(worktree=self.root, worktree_id="wt", head="abc", branch="demo")
        calls = []

        def orca(_exe, _root, *parts):
            calls.append(parts)
            if parts[:2] == ("agent", "list"):
                return {"agents": agents}
            if parts[:2] == ("agent", "installed"):
                return {"agents": [{"id": a} for a in ("codex", "antigravity", "opencode")]}
            if parts[:2] == ("account", "list"):
                return {"rateLimits": limits}
            if parts[:2] == ("agent", "launch"):
                if sum(p[:2] == ("agent", "launch") for p in calls) <= launch_fails:
                    raise ValueError("model unavailable")
                return {"outcome": {"kind": "structured", "sessionId": "new"}, "prompt": {"outcome": "sent"}}
            return {}

        with patch.object(sys, "argv", ["role", role, "demo", *argv]), \
             patch.object(sys, "stdin", io.StringIO("task")), \
             patch.object(sys, "stdout", io.StringIO()) as out, \
             patch.object(sys, "stderr", io.StringIO()), \
             patch.object(roles, "worktree", return_value=info), \
             patch.object(roles, "git_value", return_value="demo"), \
             patch.object(roles, "sessions_file", return_value=Path(self.root) / "sessions.json"), \
             patch.object(roles.time, "time", return_value=NOW / 1000), \
             patch.object(roles, "orca_executable", return_value="orca"), \
             patch.object(roles, "orca_json", side_effect=orca):
            self.assertEqual(roles.main(), 0)
        return calls, json.loads(out.getvalue())

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = tmp.name

    def launches(self, calls):
        return [p[p.index("--agent") + 1] + "/" + p[p.index("--model") + 1]
                for p in calls if p[:2] == ("agent", "launch")]

    def test_new_chat_starts_on_first_available_model(self):
        calls, out = self.run_role("planner", [], LIMITS)
        self.assertEqual(self.launches(calls), ["antigravity/claude-sonnet-5-5"])
        self.assertEqual(out["requested_model"], "claude-sonnet-5-5")
        saved = json.loads((Path(self.root) / "sessions.json").read_text())
        self.assertEqual(saved["new"][:2], ["antigravity", "claude-sonnet-5-5"])

    def test_failed_launch_moves_to_next_candidate(self):
        calls, _ = self.run_role("planner", [], {}, launch_fails=1)
        self.assertEqual(self.launches(calls), ["antigravity/gemini-4-neon", "antigravity/claude-sonnet-5-5"])

    def test_exhausted_open_chat_is_archived_and_replaced(self):
        current = dict(chat("planner"), agent="codex", model="gpt-6.2-sol")
        calls, out = self.run_role("planner", [current], LIMITS)
        self.assertIn(("chat", "rename", "--session", "planner", "--name", "Planner · demo (fallback-1)"), calls)
        self.assertNotIn(("agent", "send"), [p[:2] for p in calls])
        self.assertEqual(self.launches(calls), ["antigravity/claude-sonnet-5-5"])
        self.assertEqual(out["fallback_from"], "codex/gpt-6.2-sol")

    def test_explicit_fallback_skips_current_model(self):
        current = dict(chat("planner"), agent="antigravity", model="gemini-4-neon")
        calls, _ = self.run_role("planner", [current], {}, argv=["--fallback"])
        self.assertEqual(self.launches(calls), ["antigravity/claude-sonnet-5-5"])

    def test_flow_fallback_keeps_stage_and_fix_budget(self):
        with tempfile.TemporaryDirectory() as tmp, \
             patch.object(flow, "snapshot"), patch.object(flow, "git_value", return_value="demo"), \
             patch.object(flow, "orca_executable", return_value="orca"), \
             patch.object(flow, "orca_json", return_value={"agents": [chat("planner")]}), \
             patch.object(flow.subprocess, "run") as run:
            root = Path(tmp)
            folder = root / "docs/features/demo"
            folder.mkdir(parents=True)
            state = dict(stage="fixing", fixes=2, approved="abc", token="old")
            for name in ("spec", "implementation", "review"):
                (folder / (name + ".md")).write_text(name)
                state["report" if name == "review" else name] = flow.digest(folder / (name + ".md"))
            with patch.object(sys, "stdout", io.StringIO()):
                flow.transition(root, "demo", "fallback", None, state, root / "state.json")
            self.assertEqual((state["stage"], state["fixes"]), ("fixing", 2))
            self.assertNotEqual(state["token"], "old")
            command = run.call_args.args[0]
            self.assertIn("--fallback", command)
            self.assertIn("builder", command)
            state["stage"] = "ready"
            with self.assertRaises(ValueError):
                flow.transition(root, "demo", "fallback", None, state, root / "state.json")


class ReviewTests(unittest.TestCase):
    def test_require_both_axes_and_each_criterion(self):
        with tempfile.TemporaryDirectory() as root:
            spec, report = Path(root) / "spec.md", Path(root) / "review.md"
            spec.write_text("## Критерии приёмки\n- [ ] A\n- [x] B\n## Проверки\n- Test")
            rows = ["## Spec", "- spec.md:2 — A подтверждено тестом a",
                    "- spec.md:3 — B подтверждено тестом b", "- Итог Spec — выполнено",
                    "## Standards", "- Итог Standards — соответствует CONTRIBUTING.md"]
            report.write_text("\n".join(rows))
            flow.check_review(report, spec)
            for i in range(len(rows)):
                report.write_text("\n".join(rows[:i] + rows[i + 1:]))
                with self.subTest(missing=rows[i]), self.assertRaises(ValueError):
                    flow.check_review(report, spec)

    def test_changed_spec_rejected(self):
        with tempfile.TemporaryDirectory() as root:
            spec = Path(root) / "docs/features/demo/spec.md"
            spec.parent.mkdir(parents=True)
            spec.write_text("Новая версия")
            with self.assertRaises(ValueError):
                roles.review_spec(Path(root), "demo", "old")


class ResearchTests(unittest.TestCase):
    def test_researcher_is_independent(self):
        info = dict(worktree="/demo", worktree_id="wt", head="abc", branch="research/demo")
        with patch.object(sys, "argv", ["role", "researcher", "demo"]), \
             patch.object(sys, "stdin", io.StringIO("why")), patch.object(sys, "stdout", io.StringIO()), \
             patch.object(roles, "worktree", return_value=info) as wt, \
             patch.object(roles, "git_value", return_value="research/demo"), \
             patch.object(roles, "orca_executable", return_value="orca"), \
             patch.object(roles, "orca_json", side_effect=[{"agents": []}, {"agents": []}, {}, {
                 "outcome": {"kind": "structured", "sessionId": "new"}, "prompt": {"outcome": "sent"}}, {}]) as call:
            self.assertEqual(roles.main(), 0)
            wt.assert_called_once_with("research-demo", branch="research/demo", base=None)
            prompt = call.call_args_list[3].args[-1]
            self.assertIn("docs/research/demo.md", prompt)
            self.assertIn("Глубокий веб-поиск", prompt)
            self.assertIn("Веб-источники", prompt)
            self.assertIn((roles.HERE / "research.md").read_text(), prompt)
            self.assertNotIn("flow.py", prompt)
            self.assertNotIn("docs/features", prompt)

    def test_planner_only_receives_requested_research(self):
        with tempfile.TemporaryDirectory() as root:
            report = Path(root) / "docs/research/memory.md"
            report.parent.mkdir(parents=True)
            report.write_text("Причина расхода памяти")
            info = dict(worktree=root, worktree_id="wt", head="abc", branch="demo")
            for flags in ([], ["--research", "memory"]):
                with patch.object(sys, "argv", ["role", "planner", "demo", *flags]), \
                     patch.object(sys, "stdin", io.StringIO("plan")), patch.object(sys, "stdout", io.StringIO()), \
                     patch.object(roles, "worktree", return_value=info) as wt, \
                     patch.object(roles, "git_value", return_value="demo"), \
                     patch.object(roles, "orca_executable", return_value="orca"), \
                     patch.object(roles, "orca_json", return_value={"agents": [chat("planner")]}) as call:
                    self.assertEqual(roles.main(), 0)
                    self.assertEqual(report.read_text() in call.call_args.args[-1], bool(flags))
                    self.assertEqual(wt.call_count, 2 if flags else 1)
                    if flags:
                        wt.assert_any_call("research-memory", existing=True, branch="research/memory")

    def test_researcher_no_worktree_and_cleanup_and_quick_planner(self):
        info = dict(worktree="/repo", worktree_id="wt-main", head="abc", branch="main")
        with patch.object(sys, "argv", ["role", "researcher", "topic", "--no-worktree"]), \
             patch.object(sys, "stdin", io.StringIO("compare options")), patch.object(sys, "stdout", io.StringIO()), \
             patch.object(roles, "current_workspace_info", return_value=info) as cur, \
             patch.object(roles, "worktree") as wt, \
             patch.object(roles, "git_value", return_value="main"), \
             patch.object(roles, "orca_executable", return_value="orca"), \
             patch.object(roles, "orca_json", side_effect=[{"agents": []}, {"agents": []}, {}, {
                 "outcome": {"kind": "structured", "sessionId": "r1"}, "prompt": {"outcome": "sent"}}, {}]):
            self.assertEqual(roles.main(), 0)
            cur.assert_called_once()
            wt.assert_not_called()

        with patch.object(sys, "argv", ["role", "researcher", "topic", "--cleanup"]), \
             patch.object(sys, "stdout", io.StringIO()), \
             patch.object(roles, "worktree", return_value=dict(worktree="/tmp/r", worktree_id="wt-r", head="abc", branch="research/topic")), \
             patch.object(roles, "orca_executable", return_value="orca"), \
             patch.object(roles, "orca_json", return_value={"removed": True}) as call:
            self.assertEqual(roles.main(), 0)
            call.assert_called_once_with("orca", Path("/tmp/r").resolve(), "worktree", "rm", "--worktree", "id:wt-r", "--delete-branch")

        with patch.object(sys, "argv", ["role", "planner", "demo", "--quick"]), \
             patch.object(sys, "stdin", io.StringIO("small fix")), patch.object(sys, "stdout", io.StringIO()), \
             patch.object(roles, "worktree", return_value=dict(worktree="/tmp/f", worktree_id="wt", head="abc", branch="feature/demo")), \
             patch.object(roles, "git_value", return_value="feature/demo"), \
             patch.object(roles, "orca_executable", return_value="orca"), \
             patch.object(roles, "orca_json", return_value={"agents": [chat("planner")]}) as call:
            self.assertEqual(roles.main(), 0)
            self.assertIn("Режим QUICK", call.call_args.args[-1])


class RoleInstructionsTests(unittest.TestCase):
    def test_role_materials(self):
        expected = {
            "planner": {"planner-grilling", "domain-modeling", "to-spec"},
            "researcher": {"grilling", "research", "interview"},
            "builder": {"implement", "tdd"},
            "reviewer": {"code-review"},
        }
        all_materials = set().union(*expected.values(), {"tests", "mocking"})
        for role, materials in expected.items():
            prompt = roles.instructions(role, "demo")
            for name in all_materials:
                with self.subTest(role=role, material=name):
                    content = (roles.HERE / f"{name}.md").read_text()
                    self.assertTrue(content.strip())
                    self.assertEqual(prompt.count(content), int(name in materials))
            rules = (roles.HERE / f"role-{role}.md").read_text().replace("<slug>", "demo")
            self.assertIn(rules, prompt)
            self.assertEqual("flow.py" in prompt, role == "planner")
        self.assertIn("ponytail", roles.instructions("builder", "demo"))
        self.assertNotIn("ponytail", roles.instructions("planner", "demo"))
        self.assertIn("250", roles.instructions("reviewer", "demo"))

    def test_interactive_planner_replaces_bulk_question_template(self):
        prompt = roles.instructions("planner", "demo")
        self.assertIn("planner_question.py", prompt)
        self.assertIn("один вопрос за раз", prompt)
        self.assertNotIn("❓ **Q1**", prompt)
        self.assertNotIn("planner_question.py", roles.instructions("researcher", "demo"))

    def test_mac_dialog_passes_data_as_arguments_and_respects_cancel(self):
        question = 'Сохранить "default" в $HOME?'
        with patch.object(planner_question.subprocess, "run") as run:
            for answer in ["", "2. Нет", "Свой текст"]:
                run.return_value.stdout = answer + "\n"
                self.assertEqual(planner_question.ask(question, ["Да", "Нет"]), answer or None)
                argv = run.call_args.args[0]
                self.assertEqual(argv[-3:], [question, "1. Да (рекомендую)", "2. Нет"])
                self.assertNotIn(question, argv[2])


class FixDeliveryTests(unittest.TestCase):
    def test_only_confirmed_selection_failure_restores_fix_budget(self):
        for code in (roles.CHAT_SELECTION_FAILED, 1):
            with self.subTest(code=code), tempfile.TemporaryDirectory() as tmp, \
                 patch.object(flow, "snapshot"), patch.object(flow, "git_value", return_value="demo"), \
                 patch.object(flow, "orca_executable", return_value="orca"), \
                 patch.object(flow, "orca_json", return_value={"agents": [chat("planner")]}), \
                 patch.object(flow.subprocess, "run", side_effect=flow.subprocess.CalledProcessError(code, "dispatch")):
                root = Path(tmp)
                folder = root / "docs/features/demo"
                folder.mkdir(parents=True)
                state = dict(stage="changes", fixes=0, approved="abc", planner="old")
                for name in ("spec", "implementation", "review"):
                    artifact = folder / (name + ".md")
                    artifact.write_text(name)
                    state["report" if name == "review" else name] = flow.digest(artifact)
                path = root / "state.json"
                before = state.copy()
                path.write_text(json.dumps(state))
                with self.assertRaises((ValueError, flow.subprocess.CalledProcessError)):
                    flow.transition(root, "demo", "fix", None, state, path)
                saved = json.loads(path.read_text())
                if code == roles.CHAT_SELECTION_FAILED:
                    self.assertEqual(saved, before)
                else:
                    self.assertEqual(saved["stage"], "fixing")
                    self.assertEqual(saved["fixes"], 1)
                    self.assertTrue(saved["token"])


class ApprovalTests(unittest.TestCase):
    def test_dialog_requires_explicit_choice(self):
        with patch.object(planner_question.subprocess, "run") as run:
            for stage in ("spec", "review", "finish"):
                for result in ("confirm", "changes", "later", "", "unexpected"):
                    run.return_value.stdout = result + "\n"
                    self.assertEqual(planner_question.confirm(stage, "demo", "123"),
                                     result if result in ("confirm", "changes") else "later")
                    self.assertIn("123", run.call_args.args[0][-2])

    def test_approval_is_bound_to_draft_and_review_sha(self):
        with tempfile.TemporaryDirectory() as tmp, \
             patch.object(flow, "orca_executable", return_value="orca"), \
             patch.object(flow, "orca_json", return_value={"agents": [chat("planner")]}), \
             patch.object(flow, "git_value", return_value="demo"), \
             patch.object(flow.subprocess, "run") as run:
            root = Path(tmp)
            folder = root / "docs/features/demo"
            folder.mkdir(parents=True)
            spec = folder / "spec.md"
            spec.write_text("- Ревизия — 2\n- Состояние — черновик\n## Критерии приёмки\n- [ ] A\n")
            state = {}
            def act(action, arg=None):
                flow.transition(root, "demo", action, arg, state, root / "state.json")
            with patch.object(sys, "stdout", io.StringIO()) as out:
                act("proposal")
                proposal = json.loads(out.getvalue())
            self.assertEqual(proposal["rev"], "2")
            spec.write_text(spec.read_text() + "- [ ] B\n")
            with self.assertRaises(ValueError):
                act("build", proposal["draft"])
            self.assertEqual(roles.field(spec, "Состояние"), "черновик")
            run.assert_not_called()
            act("build", flow.digest(spec))
            self.assertEqual(roles.field(spec, "Состояние"), "согласована")
            self.assertEqual(state["spec"], flow.digest(spec))
            run.assert_called_once()
            impl = folder / "implementation.md"
            impl.write_text("test")
            state.update(stage="ready", end="abc1234", implementation=flow.digest(impl))
            with patch.object(flow, "snapshot"):
                with self.assertRaises(ValueError):
                    act("approve", "old")
                run.assert_called_once()
                act("approve", "abc1234")
                self.assertEqual(state["stage"], "reviewing")
                self.assertEqual(run.call_count, 2)

    def test_planner_offers_native_approval_for_both_stages(self):
        prompt = roles.instructions("planner", "demo")
        for marker in ("OpenCode", "`question`", "request_user_input_async", "AskUserQuestion",
                       "FLOW build DRAFT", "FLOW approve SHA", "CONFIRM spec demo REV",
                       "CONFIRM review demo SHA", "CONFIRM finish demo END", "FLOW cleanup COMMIT"):
            self.assertIn(marker, prompt)
        self.assertNotIn("отдельными явными сообщениями", prompt)

    def test_main_orchestrator_rules_and_planner_brief_handoff(self):
        project_dir = Path(__file__).resolve().parents[1] / "project"
        agents_md = (project_dir / "AGENTS.md").read_text()
        orch_md = (project_dir / "docs/agent-workflow/role-orchestrator.md").read_text()
        orch_skill = (project_dir / ".agents/skills/orchestrator/SKILL.md").read_text()
        planner_prompt = roles.instructions("planner", "demo")

        self.assertIn("role-orchestrator.md", agents_md)
        self.assertIn("не редактируй код", agents_md)
        for marker in ("planner_question.py", "--quick", "feature_role.py", "Продолжить обсуждение",
                       "Уже принятые решения", "Фронтенд и UI-задачи", "UI-аудит", "только по согласованию"):
            self.assertIn(marker, orch_md)
        self.assertIn("role-orchestrator.md", orch_skill)
        self.assertIn("брифом от Оркестратора", planner_prompt)
        self.assertIn("только по согласованию с пользователем", planner_prompt)
