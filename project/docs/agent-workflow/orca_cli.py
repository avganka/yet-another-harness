"""Invoke the local Orca CLI and unpack its JSON replies."""

import json
import os
import shlex
import shutil
import subprocess
import sys
from pathlib import Path


def orca_executable() -> str:
    configured = os.environ.get("ORCA_CLI_COMMAND")
    if configured:
        candidates = (configured,)
    elif sys.platform.startswith("linux"):
        candidates = ("orca-ide",)
    else:
        candidates = ("orca", "/Applications/Orca.app/Contents/Resources/bin/orca")
    for candidate in candidates:
        executable = shutil.which(candidate)
        if executable:
            return executable
    raise ValueError("CLI Orca не найден. Запусти команду из терминала Orca или укажи ORCA_CLI_COMMAND.")


def orca_json(executable: str, workspace: Path, *args: str) -> dict:
    env = () if args[:1] == ("account",) else ("--environment", "local")
    command = [executable, *args, *env, "--json"]
    process = subprocess.run(command, cwd=workspace, capture_output=True, text=True, check=False)
    try:
        payload = json.loads(process.stdout)
    except json.JSONDecodeError as error:
        detail = process.stderr.strip() or process.stdout.strip() or "нет ответа"
        raise ValueError(f"Orca {' '.join(args[:2])}: {detail}") from error
    if not isinstance(payload, dict):
        raise ValueError(f"Orca {' '.join(args[:2])}: неожиданный ответ")
    result = payload.get("result")
    if payload.get("ok") is True and process.returncode == 0 and isinstance(result, dict):
        return result
    error = payload.get("error")
    if not isinstance(error, dict):
        raise ValueError(f"Orca {' '.join(args[:2])}: неожиданный ответ")
    detail = error.get("message", "неизвестная ошибка")
    data = error.get("data")
    recovery = data.get("recoveryCommand") if isinstance(data, dict) else None
    if isinstance(recovery, list) and all(isinstance(part, str) for part in recovery):
        detail = f"{detail}\nПовтори именно эту команду из {workspace}:\n{shlex.join(recovery)}"
    raise ValueError(f"Orca {' '.join(args[:2])} ({error.get('code', 'error')}): {detail}")
