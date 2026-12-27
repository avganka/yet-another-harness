"""One local, locked state machine per feature. No daemon or Bots."""
import argparse
import fcntl
import hashlib
import json
import re
import secrets
import shlex
import subprocess
import sys
from pathlib import Path

from feature_role import CHAT_SELECTION_FAILED, HERE, criterion_lines, field, role_chat, snapshot
from feature_worktree import git_value
from gates import (
    check_project_gate,
    check_secrets,
    check_workspace_project_gates,
    check_workspace_secrets,
    check_workspace_write_zones,
    check_write_zones,
    extract_review_issues,
    file_digest,
    is_repeated_rejection,
    record_metric,
)
from orca_cli import orca_executable, orca_json


def require(ok, message):
    if not ok:
        raise ValueError(message)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def state_path(root, slug):
    return Path(git_value(root, "rev-parse", "--absolute-git-dir")) / f"orca-{slug}.json"


def check_review(report, spec):
    sections = re.split(r"^## (.+)$", report.read_text(), flags=re.MULTILINE)
    for axis in ("Spec", "Standards"):
        bodies = [body for name, body in zip(sections[1::2], sections[2::2]) if name.strip() == axis]
        require(len(bodies) == 1, f"Нужен один раздел {axis} в review.md.")
        body = bodies[0]
        require(re.search(rf"^- Итог {axis} — (?![.…]+$)\S", body, re.MULTILINE)
                and not re.search(r" — (?:…|\.\.\.)\s*$", body, re.MULTILINE),
                f"Заполни раздел {axis} и поле «Итог {axis}» в review.md.")
        if axis == "Spec":
            criteria = list(criterion_lines(spec.read_text()))
            require(criteria, "В spec.md нужен список в разделе «Критерии приёмки».")
            for number in criteria:
                require(re.search(rf"^- spec\.md:{number} — \S", body, re.MULTILINE),
                        f"Нет результата для критерия spec.md:{number} в разделе Spec.")


def _resolve_workspace_ends(root, cfg, raw_value, expected_repos):
    import workspace as ws
    parsed = ws.parse_repo_shas(raw_value)
    require(set(parsed) == set(expected_repos),
            f"Ожидались SHA ровно для репозиториев: {', '.join(sorted(expected_repos))}.")
    resolved = {}
    for name in sorted(parsed):
        wt = ws.repo_worktree_path(root, cfg, name)
        resolved[name] = git_value(wt, "rev-parse", "--verify", parsed[name] + "^{commit}")
    return resolved, ws.format_repo_shas(resolved)


def transition(root, slug, action, arg, state, path):
    folder = root / "docs/features" / slug
    spec, impl, report = [folder / name for name in ("spec.md", "implementation.md", "review.md")]
    stage = state.get("stage", "new")
    count = state.get("fixes", 0)
    is_ws = (Path(root) / "workspace.json").is_file()
    ws_cfg = None
    if is_ws:
        import workspace as ws
        ws_cfg = ws.load_config(root)

    def save(next_stage):
        state["stage"] = next_stage
        tmp = path.with_suffix(".tmp")
        tmp.write_text(json.dumps(state, ensure_ascii=False))
        tmp.replace(path)
        print(next_stage, "fixes", state.get("fixes", 0))

    if action == "status":
        import preview
        payload = {k: v for k, v in state.items() if k != "token"}
        active_previews = preview.status(root, slug)
        if active_previews:
            payload["preview"] = active_previews
        print(json.dumps(payload, ensure_ascii=False))
        return
    if action in ("preview", "preview-stop"):
        import preview
        if action == "preview-stop":
            print(json.dumps(preview.stop(root, slug, service=arg), ensure_ascii=False))
            return
        require(stage in ("ready", "reviewing", "accepted", "changes", "fixed", "limit"),
                "Превью доступно после сборки Builder (на этапах ready, accepted и при разборе правок).")
        print(json.dumps(preview.start(root, slug, state, service=arg), ensure_ascii=False))
        return
    if action in ("finish-plan", "finish", "cleanup"):
        import finish
        if action == "finish-plan":
            info = finish.plan(root, slug, state)
            print(json.dumps(dict(info, fingerprint=finish.fingerprint(info)), ensure_ascii=False))
        elif action == "finish":
            state["merged"] = finish.merge(root, slug, state, arg)
            save("merged")
            record_metric(root, slug, state, "merged")
            print(json.dumps(state["merged"], ensure_ascii=False))
        else:
            print(json.dumps(finish.cleanup(root, state, arg), ensure_ascii=False))
        return
    require(stage != "merged", "Фича уже в main. Доступны status и cleanup.")
    if action == "proposal":
        require(field(spec, "Состояние") == "черновик", "Нужен черновик спецификации.")
        out = {"rev": field(spec, "Ревизия"), "draft": digest(spec)}
        if is_ws:
            out["repos"] = ws.parse_affected_repos(field(spec, "Затронутые репозитории"), ws_cfg)
        print(json.dumps(out, ensure_ascii=False))
        return
    if action == "cancel":
        state.pop("token", None)
        save("cancelled")
        return
    if action != "build":
        require(state.get("spec") == digest(spec), "Спека изменилась. Согласуйте новую ревизию.")
    if action in ("done", "blocked"):
        require(stage in ("building","fixing","reviewing","syncing") and arg and arg == state.get("token"),
                "Устаревший или повторный ответ.")
        event = "blocked"
        sync_done = False
        if action == "done":
            if is_ws:
                snapshot(root, slug, "reviewer", state=state)
                base_sha = field(impl, "Базовый SHA всей фичи")
                repos_state = state.get("repos") or {}
                end_map, end = _resolve_workspace_ends(root, ws_cfg, field(impl, "Итоговый SHA кода"), repos_state)
            else:
                snapshot(root, slug, "reviewer")
                base_sha = field(impl, "Базовый SHA всей фичи")
                end = field(impl, "Итоговый SHA кода")
                end_map = None
            if stage == "reviewing":
                require(end == state["end"] and digest(impl) == state["implementation"],
                        "Снимок изменился во время ревью.")
                if is_ws:
                    check_workspace_write_zones(
                        root, slug, "reviewer", ws_cfg, repos_state, end_map,
                        expected_digests=state.get("zone_digests"),
                        readonly_heads=state.get("readonly_heads"),
                    )
                    _, report_end = _resolve_workspace_ends(
                        root, ws_cfg, field(report, "Итоговый SHA кода"), repos_state
                    )
                    require(field(report, "Ревизия spec.md") == state["rev"]
                            and field(report, "Базовый SHA всей фичи") == base_sha
                            and report_end == end, "Отчёт не соответствует снимку.")
                else:
                    check_write_zones(root, slug, "reviewer", base_sha, end,
                                      expected_digests=state.get("zone_digests"))
                    require(field(report, "Ревизия spec.md") == state["rev"]
                            and field(report, "Базовый SHA всей фичи") == base_sha
                            and field(report, "Итоговый SHA кода") == end, "Отчёт не соответствует снимку.")
                verdict = field(report, "Вердикт")
                if verdict != "проверка заблокирована":
                    check_review(report, spec)
                event = {"принято":"accepted", "нужны правки":"changes" if count < 3 else "limit",
                         "проверка заблокирована":"blocked"}[verdict]
                state["report"] = digest(report)
                if verdict == "нужны правки":
                    curr_issues = extract_review_issues(report)
                    state["repeated_rejection"] = is_repeated_rejection(state.get("last_review_issues"), curr_issues)
                    state["last_review_issues"] = curr_issues
                else:
                    state.pop("repeated_rejection", None)
                    if verdict == "принято":
                        state.pop("last_review_issues", None)
                if verdict != "проверка заблокирована":
                    state["reviewed_spec"] = state["spec"]
            elif stage == "syncing":
                prev_end = state.get("sync_base_end", state["end"])
                require(end != prev_end, "Нет нового коммита синхронизации с main.")
                if is_ws:
                    prev_repos = state.get("sync_base_repos") or state.get("repos_end") or {}
                    for name in sorted(repos_state):
                        wt = ws.repo_worktree_path(root, ws_cfg, name)
                        git_value(wt, "merge-base", "--is-ancestor", prev_repos[name], end_map[name])
                    check_workspace_write_zones(
                        root, slug, "builder", ws_cfg, repos_state, end_map,
                        expected_digests=state.get("zone_digests"),
                        readonly_heads=state.get("readonly_heads"),
                    )
                    check_workspace_secrets(root, ws_cfg, repos_state, end_map)
                    check_workspace_project_gates(root, ws_cfg, repos_state)
                    state.update(end=end, repos_end=end_map, implementation=digest(impl))
                    state.pop("sync_base_repos", None)
                else:
                    git_value(root, "merge-base", "--is-ancestor", prev_end, end)
                    check_write_zones(root, slug, "builder", base_sha, end,
                                      expected_digests=state.get("zone_digests"))
                    check_secrets(root, base_sha, end)
                    check_project_gate(root)
                    state.update(end=end, implementation=digest(impl))
                state.pop("sync_base_end", None)
                event = "accepted"
                sync_done = True
            else:
                if stage == "fixing":
                    require(end != state["end"], "Нет нового результата исправлений.")
                    state["prev_end"] = state["end"]
                    if is_ws:
                        state["prev_repos_end"] = state.get("repos_end")
                else:
                    state.pop("prev_end", None)
                    state.pop("prev_repos_end", None)
                if is_ws:
                    check_workspace_write_zones(
                        root, slug, "builder", ws_cfg, repos_state, end_map,
                        expected_digests=state.get("zone_digests"),
                        readonly_heads=state.get("readonly_heads"),
                    )
                    check_workspace_secrets(root, ws_cfg, repos_state, end_map)
                    check_workspace_project_gates(root, ws_cfg, repos_state)
                    state.update(end=end, repos_end=end_map, implementation=digest(impl))
                else:
                    check_write_zones(root, slug, "builder", base_sha, end,
                                      expected_digests=state.get("zone_digests"))
                    check_secrets(root, base_sha, end)
                    check_project_gate(root)
                    state.update(end=end, implementation=digest(impl))
                event = "ready" if stage == "building" else "fixed"
        state.pop("token")
        state.pop("zone_digests", None)
        save(event)
        if event in ("accepted", "limit", "blocked"):
            record_metric(root, slug, state, event)
        note = " (после синхронизации с main)" if sync_done else ""
        escalation = (
            " Повторный отказ по тем же замечаниям — не запускай FLOW fix автоматически, "
            "подними уровень и согласуй с пользователем."
            if event == "changes" and state.get("repeated_rejection") else ""
        )
        msg = (f"[Orca flow] {slug} — {event}{note}, исправлений {count}/3.{escalation} "
               f"Сверь status и выполни инструкции Planner для этого события. "
               "Это служебное сообщение, оно не даёт согласия пользователя.")
        orca_json(orca_executable(), root, "agent","send","orca_session_id:"+state["planner"],"--text",msg)
        return

    previous = state.copy()
    branch = git_value(root, "branch", "--show-current")
    default_branch = ws_cfg["default_branch"] if is_ws else "main"
    require(branch and branch not in ("main", default_branch), "Для работы агентов нужна ветка фичи вне main.")
    if action == "build":
        require(stage not in ("building","fixing","reviewing","changes","fixed","limit"),
                "Этап занят или требуется решение пользователя.")
        if arg is not None:
            data = spec.read_bytes()
            require(hashlib.sha256(data).hexdigest() == arg, "Черновик изменился. Запроси новое согласование.")
            require(field(spec, "Состояние") == "черновик" and re.fullmatch("[1-9][0-9]*", field(spec, "Ревизия"))
                    and any(criterion_lines(data.decode())), "Проверь ревизию, состояние и критерии черновика.")
            if is_ws:
                ws.parse_affected_repos(field(spec, "Затронутые репозитории"), ws_cfg)
            approved, n = re.subn(r"(?m)^- Состояние — черновик(?=\r?$)", "- Состояние — согласована", data.decode())
            require(n == 1, "Проверь поле состояния черновика.")
            spec.write_bytes(approved.encode())
        if is_ws:
            affected = ws.parse_affected_repos(field(spec, "Затронутые репозитории"), ws_cfg)
            repos_state, readonly_heads = ws.ensure_feature_worktrees(
                root, slug, affected, branch, existing=state.get("repos")
            )
            state["repos"] = repos_state
            state["readonly_heads"] = readonly_heads
        snapshot(root, slug, "builder")
        require(stage != "ready" or state["spec"] != digest(spec), "Реализация уже готова.")
        state.update(spec=digest(spec), rev=field(spec,"Ревизия"))
        next_stage = "building"
    elif action == "sync":
        require(stage == "accepted" or (stage in ("blocked", "cancelled") and state.get("sync_base_end")),
                "Синхронизация с main доступна только после приёмки Reviewer.")
        require(state.get("report") and digest(report) == state["report"], "Нет принятого ревью.")
        snapshot(root, slug, "builder")
        if stage == "accepted":
            state["sync_base_end"] = state["end"]
            if is_ws:
                state["sync_base_repos"] = state.get("repos_end")
        next_stage = "syncing"
    elif action == "fallback":
        require(stage in ("building", "fixing", "reviewing", "syncing"),
                "Переключение модели доступно только для активного этапа building, fixing, syncing или reviewing.")
        if stage == "reviewing":
            require(state.get("approved"), "Ревью не подтверждено.")
            if is_ws:
                snapshot(root, slug, "reviewer", state=state)
            else:
                snapshot(root, slug, "reviewer")
            require(state["implementation"] == digest(impl), "Реализация изменилась.")
        else:
            if stage == "fixing":
                require(state.get("approved") and digest(report) == state["report"],
                        "Ревью или отчёт изменились.")
            elif stage == "syncing":
                require(state.get("report") and digest(report) == state["report"], "Нет принятого ревью.")
            snapshot(root, slug, "builder")
        state["fallbacks"] = int(state.get("fallbacks", 0)) + 1
        next_stage = stage
    else:
        if action == "approve":
            import preview
            preview.stop(root, slug)
        if is_ws:
            snapshot(root, slug, "reviewer", state=state)
        else:
            snapshot(root, slug, "reviewer")
        require(state["implementation"] == digest(impl), "Реализация изменилась.")
        if action == "approve":
            approved_match = arg == state["end"]
            if not approved_match and is_ws and arg:
                try:
                    _, canonical_arg = _resolve_workspace_ends(root, ws_cfg, arg, state.get("repos") or {})
                    approved_match = canonical_arg == state["end"]
                except ValueError:
                    approved_match = False
            require(stage == "ready" and approved_match, "Нужно подтверждение текущего SHA.")
            state["approved"] = state["end"]
            next_stage = "reviewing"
        else:
            require(state.get("approved"), "Ревью не подтверждено.")
            if action == "fix":
                require(stage == "changes" and count < 3 and digest(report) == state["report"],
                        "Исправления недоступны или достигнут лимит.")
                state["fixes"] = count + 1
                next_stage = "fixing"
            else:
                require(stage == "fixed", "Нет готовых исправлений.")
                next_stage = "reviewing"
    exe = orca_executable()
    listing = orca_json(exe, root, "agent", "list", "--worktree", f"path:{root}")
    planner = role_chat(listing, "planner", slug)
    require(planner, "Не найден чат Planner.")
    if action in ("build", "fix", "sync"):
        import preview
        preview.stop(root, slug)
    if action == "build":
        state.pop("approved", None)
        state.pop("sync_base_end", None)
        state.pop("sync_base_repos", None)
        state.pop("last_review_issues", None)
        state.pop("repeated_rejection", None)
    state.update(planner=planner["orcaSessionId"], token=secrets.token_hex(12))
    role = "reviewer" if next_stage == "reviewing" else "builder"
    watched = ("analysis.md", "spec.md", "implementation.md") if role == "reviewer" else ("analysis.md", "spec.md", "review.md")
    state["zone_digests"] = {
        f"docs/features/{slug}/{name}": file_digest(folder / name)
        for name in watched
        if (folder / name).is_file()
    }
    if next_stage == "fixing":
        task = "Исправь только замечания review.md и заново проверь всю фичу."
    elif next_stage == "syncing":
        if is_ws:
            cmds = "; ".join(
                (f"git merge {rs['default_branch']}" if name == ws.WORKSPACE_REPO_NAME
                 else f"git -C {ws_cfg['repos_dir']}/{name} merge {rs['default_branch']}")
                for name, rs in sorted((state.get("repos") or {}).items())
            )
            task = (f"Подтяни актуальные основные ветки в затронутых репозиториях ({cmds}, без rebase и переписывания истории), "
                    "разреши конфликты с сохранением принятых изменений фичи, прогони все согласованные проверки, "
                    "закоммить результаты в ветках фичи и обнови в implementation.md «Итоговый SHA кода» и результаты проверок "
                    "(сохрани «Состояние — готова к ревью» и прежний «Базовый SHA всей фичи»). spec.md и review.md не меняй.")
        else:
            task = (f"Подтяни актуальную локальную main в ветку {branch} через git merge main (без rebase и переписывания истории), "
                    "разреши конфликты с сохранением принятых изменений фичи и правок из main, прогони все согласованные проверки, "
                    f"закоммить результат в ветке {branch} и обнови в implementation.md «Итоговый SHA кода» и результаты проверок "
                    "(сохрани «Состояние — готова к ревью» и прежний «Базовый SHA всей фичи»). spec.md и review.md не меняй.")
    else:
        task = "Выполни этап по текущей спецификации."
    callback = shlex.join(["python3","-B",str(HERE/"flow.py"),slug])
    if role == "builder":
        if is_ws:
            task += (f" Пользователь разрешил локальные коммиты реализации и исправлений в ветке {branch} "
                     "каждого затронутого репозитория без дополнительного подтверждения. "
                     "Перед коммитом проверь ветку. В основную ветку не коммить. Не делай push.")
        else:
            task += (f" Пользователь разрешил локальные коммиты реализации и исправлений в ветке {branch} "
                     "без дополнительного подтверждения. Перед коммитом проверь ветку. В main не коммить. Не делай push.")
        if action == "fallback":
            task += " Предыдущий чат роли остановлен по лимиту или сбою — перед правками сверь git status и текущие файлы фичи."
    task += (f"\nПосле сохранения результата обязательно выполни из корня фичи {callback} done {state['token']}. "
             f"При блокере опиши его в артефакте и выполни {callback} blocked {state['token']}. "
             "Если done уже сохранил состояние, не дублируй ответ. Не запускай другие роли.")
    command = [sys.executable, "-B", str(HERE / "feature_role.py"), role, slug, "--branch",
               branch, "--dispatch", state["token"], *(["--fallback"] if action == "fallback" else [])]
    save(next_stage)
    try:
        subprocess.run(command, cwd=root, input=task, text=True, check=True)
    except subprocess.CalledProcessError as error:
        if error.returncode != CHAT_SELECTION_FAILED:
            raise
        # The child rejected the chat before attempting delivery. Keep the same fix budget.
        state.clear()
        state.update(previous)
        save(stage)
        raise ValueError("Чат не выбран. Отправки не было, предыдущий этап восстановлен.") from error


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("slug")
    parser.add_argument("action", choices="status proposal build approve fix recheck sync fallback preview preview-stop done blocked cancel finish-plan finish cleanup".split())
    parser.add_argument("arg", nargs="?")
    args = parser.parse_args()
    require(re.fullmatch("[a-z0-9]+(?:-[a-z0-9]+)*",args.slug), "Проверь slug.")
    root = Path(git_value(Path.cwd(),"rev-parse","--show-toplevel"))
    path = state_path(root,args.slug)
    with path.with_suffix(".lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        transition(root,args.slug,args.action,args.arg,json.loads(path.read_text()) if path.exists() else {},path)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
