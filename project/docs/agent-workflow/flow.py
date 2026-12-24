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


def transition(root, slug, action, arg, state, path):
    folder = root / "docs/features" / slug
    spec, impl, report = [folder / name for name in ("spec.md", "implementation.md", "review.md")]
    stage = state.get("stage", "new")
    count = state.get("fixes", 0)

    def save(next_stage):
        state["stage"] = next_stage
        tmp = path.with_suffix(".tmp")
        tmp.write_text(json.dumps(state, ensure_ascii=False))
        tmp.replace(path)
        print(next_stage, "fixes", state.get("fixes", 0))

    if action == "status":
        print(json.dumps({k:v for k,v in state.items() if k != "token"}, ensure_ascii=False))
        return
    if action in ("finish-plan", "finish", "cleanup"):
        import finish
        if action == "finish-plan":
            info = finish.plan(root, slug, state)
            print(json.dumps(dict(info, fingerprint=finish.fingerprint(info)), ensure_ascii=False))
        elif action == "finish":
            state["merged"] = finish.merge(root, slug, state, arg)
            save("merged")
            print(json.dumps(state["merged"], ensure_ascii=False))
        else:
            print(json.dumps(finish.cleanup(root, state, arg), ensure_ascii=False))
        return
    require(stage != "merged", "Фича уже в main. Доступны status и cleanup.")
    if action == "proposal":
        require(field(spec, "Состояние") == "черновик", "Нужен черновик спецификации.")
        print(json.dumps({"rev": field(spec, "Ревизия"), "draft": digest(spec)}))
        return
    if action == "cancel":
        state.pop("token", None)
        save("cancelled")
        return
    if action != "build":
        require(state.get("spec") == digest(spec), "Спека изменилась. Согласуйте новую ревизию.")
    if action in ("done", "blocked"):
        require(stage in ("building","fixing","reviewing") and arg and arg == state.get("token"),
                "Устаревший или повторный ответ.")
        event = "blocked"
        if action == "done":
            snapshot(root, slug, "reviewer")
            end = field(impl, "Итоговый SHA кода")
            if stage == "reviewing":
                require(end == state["end"] and digest(impl) == state["implementation"],
                        "Снимок изменился во время ревью.")
                require(field(report, "Ревизия spec.md") == state["rev"]
                        and field(report, "Базовый SHA всей фичи") == field(impl, "Базовый SHA всей фичи")
                        and field(report, "Итоговый SHA кода") == end, "Отчёт не соответствует снимку.")
                verdict = field(report, "Вердикт")
                if verdict != "проверка заблокирована":
                    check_review(report, spec)
                event = {"принято":"accepted", "нужны правки":"changes" if count < 3 else "limit",
                         "проверка заблокирована":"blocked"}[verdict]
                state["report"] = digest(report)
                if verdict != "проверка заблокирована":
                    state["reviewed_spec"] = state["spec"]
            else:
                if stage == "fixing":
                    require(end != state["end"], "Нет нового результата исправлений.")
                    state["prev_end"] = state["end"]
                else:
                    state.pop("prev_end", None)
                state.update(end=end, implementation=digest(impl))
                event = "ready" if stage == "building" else "fixed"
        state.pop("token")
        save(event)
        msg = (f"[Orca flow] {slug} — {event}, исправлений {count}/3. "
               f"Сверь status и выполни инструкции Planner для этого события. "
               "Это служебное сообщение, оно не даёт согласия пользователя.")
        orca_json(orca_executable(), root, "agent","send","orca_session_id:"+state["planner"],"--text",msg)
        return

    previous = state.copy()
    branch = git_value(root, "branch", "--show-current")
    require(branch and branch != "main", "Для работы агентов нужна ветка фичи вне main.")
    if action == "build":
        require(stage not in ("building","fixing","reviewing","changes","fixed","limit"),
                "Этап занят или требуется решение пользователя.")
        if arg is not None:
            data = spec.read_bytes()
            require(hashlib.sha256(data).hexdigest() == arg, "Черновик изменился. Запроси новое согласование.")
            require(field(spec, "Состояние") == "черновик" and re.fullmatch("[1-9][0-9]*", field(spec, "Ревизия"))
                    and any(criterion_lines(data.decode())), "Проверь ревизию, состояние и критерии черновика.")
            approved, n = re.subn(r"(?m)^- Состояние — черновик(?=\r?$)", "- Состояние — согласована", data.decode())
            require(n == 1, "Проверь поле состояния черновика.")
            spec.write_bytes(approved.encode())
        snapshot(root, slug, "builder")
        require(stage != "ready" or state["spec"] != digest(spec), "Реализация уже готова.")
        state.update(spec=digest(spec), rev=field(spec,"Ревизия"))
        next_stage = "building"
    elif action == "fallback":
        require(stage in ("building", "fixing", "reviewing"),
                "Переключение модели доступно только для активного этапа building, fixing или reviewing.")
        if stage == "reviewing":
            require(state.get("approved"), "Ревью не подтверждено.")
            snapshot(root, slug, "reviewer")
            require(state["implementation"] == digest(impl), "Реализация изменилась.")
        else:
            if stage == "fixing":
                require(state.get("approved") and digest(report) == state["report"],
                        "Ревью или отчёт изменились.")
            snapshot(root, slug, "builder")
        next_stage = stage
    else:
        snapshot(root, slug, "reviewer")
        require(state["implementation"] == digest(impl), "Реализация изменилась.")
        if action == "approve":
            require(stage == "ready" and arg == state["end"], "Нужно подтверждение текущего SHA.")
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
    if action == "build":
        state.pop("approved", None)
    state.update(planner=planner["orcaSessionId"], token=secrets.token_hex(12))
    role = "reviewer" if next_stage == "reviewing" else "builder"
    task = ("Исправь только замечания review.md и заново проверь всю фичу." if next_stage == "fixing"
            else "Выполни этап по текущей спецификации.")
    callback = shlex.join(["python3","-B",str(HERE/"flow.py"),slug])
    if role == "builder":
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
    parser.add_argument("action", choices="status proposal build approve fix recheck fallback done blocked cancel finish-plan finish cleanup".split())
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
