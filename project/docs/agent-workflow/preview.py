"""Start and stop local frontend preview servers inside a feature worktree and open them in Orca browser."""
from __future__ import annotations

import json
import os
import re
import shlex
import signal
import socket
import subprocess
import time
import urllib.error
import urllib.request
from pathlib import Path

from orca_cli import orca_executable, orca_json

URL_RE = re.compile(r"https?://(?:localhost|127\.0\.0\.1|0\.0\.0\.0|\[::1\]):\d+(?:/[^\s\"'<>]*)?")
DEFAULT_READY_TIMEOUT = 30
_ACTIVE_PROCS: dict[int, subprocess.Popen] = {}


def _git_dir(root: Path) -> Path | None:
    root = Path(root)
    dot_git = root / ".git"
    if dot_git.is_dir():
        return dot_git.resolve()
    if dot_git.is_file():
        try:
            text = dot_git.read_text(encoding="utf-8", errors="replace").strip()
        except OSError:
            return None
        if text.startswith("gitdir:"):
            target = Path(text.split(":", 1)[1].strip())
            if not target.is_absolute():
                target = (root / target).resolve()
            return target if target.is_dir() else None
    return None


def _state_file(root: Path, slug: str) -> Path:
    git_dir = _git_dir(root)
    if git_dir is None:
        raise ValueError(f"Не удалось определить git-каталог для {root}.")
    return git_dir / f"orca-preview-{slug}.json"


def _log_file(root: Path, slug: str, label: str) -> Path:
    safe = re.sub(r"[^a-z0-9._-]+", "-", label.lower()).strip("-") or "app"
    return _state_file(root, slug).parent / f"orca-preview-{slug}-{safe}.log"


def load_preview_state(root: Path, slug: str) -> dict:
    path = _state_file(root, slug)
    if not path.is_file():
        return {"services": {}}
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
        if isinstance(data, dict) and isinstance(data.get("services"), dict):
            return data
    except (OSError, json.JSONDecodeError):
        pass
    return {"services": {}}


def _save_preview_state(root: Path, slug: str, data: dict) -> None:
    path = _state_file(root, slug)
    if not data.get("services"):
        if path.exists():
            path.unlink()
        return
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(data, ensure_ascii=False, indent=2), encoding="utf-8")
    tmp.replace(path)


def _pid_alive(pid: int | None) -> bool:
    if not isinstance(pid, int) or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True


def _pick_free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


def _normalize_url(raw: str) -> str:
    return raw.replace("://0.0.0.0:", "://127.0.0.1:").replace("://[::1]:", "://127.0.0.1:").rstrip(".,;)")


def _url_responds(url: str, timeout: float = 1.0) -> bool:
    try:
        req = urllib.request.Request(url, method="GET")
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status < 600
    except urllib.error.HTTPError as err:
        return err.code < 600
    except Exception:
        return False


def _detect_package_manager(repo_path: Path) -> str:
    if (repo_path / "pnpm-lock.yaml").is_file():
        return "pnpm"
    if (repo_path / "yarn.lock").is_file():
        return "yarn"
    if (repo_path / "bun.lockb").is_file() or (repo_path / "bun.lock").is_file():
        return "bun"
    return "npm"


def _load_service_preview_config(repo_path: Path, ws_entry: dict | None = None) -> dict:
    cfg: dict = {}
    if isinstance(ws_entry, dict):
        for key in ("preview_command", "preview_url", "preview_ready_timeout"):
            if ws_entry.get(key) is not None:
                cfg[key] = ws_entry[key]
    for candidate in (repo_path / ".orca-gates.json", repo_path / "docs/agent-workflow/gates.json"):
        if candidate.is_file():
            try:
                loaded = json.loads(candidate.read_text(encoding="utf-8"))
                if isinstance(loaded, dict):
                    for key in ("preview_command", "preview_url", "preview_ready_timeout"):
                        if loaded.get(key) is not None:
                            cfg[key] = loaded[key]
            except (OSError, json.JSONDecodeError):
                pass
            break
    return cfg


def resolve_preview_command(repo_path: Path, port: int, ws_entry: dict | None = None) -> tuple[str, str, int]:
    """Return (command, default_url, ready_timeout) for launching a local preview server."""
    repo_path = Path(repo_path)
    cfg = _load_service_preview_config(repo_path, ws_entry=ws_entry)
    timeout = int(cfg.get("preview_ready_timeout") or DEFAULT_READY_TIMEOUT)
    default_url = str(cfg.get("preview_url") or f"http://127.0.0.1:{port}").replace("{port}", str(port))

    explicit = cfg.get("preview_command")
    if isinstance(explicit, str) and explicit.strip():
        return explicit.strip().replace("{port}", str(port)), default_url, timeout

    pkg_file = repo_path / "package.json"
    if pkg_file.is_file():
        try:
            pkg = json.loads(pkg_file.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            pkg = {}
        scripts = pkg.get("scripts") if isinstance(pkg, dict) and isinstance(pkg.get("scripts"), dict) else {}
        pm = _detect_package_manager(repo_path)
        for script_name in ("dev", "start", "preview"):
            raw_script = scripts.get(script_name)
            if not isinstance(raw_script, str) or not raw_script.strip():
                continue
            low = raw_script.lower()
            sep = " -- " if pm == "npm" else " "
            if "vite" in low or any(repo_path.glob("vite.config.*")):
                return f"{pm} run {script_name}{sep}--port {port} --host 127.0.0.1 --strictPort", default_url, timeout
            if "next " in low or low.startswith("next"):
                return f"{pm} run {script_name}{sep}-p {port} -H 127.0.0.1", default_url, timeout
            if "astro" in low or "nuxt" in low:
                return f"{pm} run {script_name}{sep}--port {port} --host 127.0.0.1", default_url, timeout
            return f"{pm} run {script_name}", default_url, timeout

    for html_candidate in ("index.html", "public/index.html", "dist/index.html"):
        if (repo_path / html_candidate).is_file():
            serve_dir = (repo_path / html_candidate).parent
            if serve_dir == repo_path:
                return f"python3 -m http.server {port} --bind 127.0.0.1", default_url, timeout
            return (
                f"python3 -m http.server {port} --bind 127.0.0.1 --directory {shlex.quote(str(serve_dir))}",
                default_url,
                timeout,
            )

    raise ValueError(
        f"Не удалось автоматически определить команду запуска превью в {repo_path}. "
        "Укажи preview_command в .orca-gates.json (например, {\"preview_command\": \"npm run dev -- --port {port}\"})."
    )


def _resolve_targets(root: Path, state: dict, service: str | None = None) -> list[dict]:
    """Return list of frontend preview target dicts ({name, cwd, main_path, ws_entry})."""
    import workspace as ws

    root = Path(root).resolve()
    if (root / "workspace.json").is_file():
        cfg = ws.load_config(root)
        repos_state = state.get("repos") or {}
        candidates = (
            [n for n in sorted(repos_state) if n != ws.WORKSPACE_REPO_NAME and n in cfg["repos"]]
            if repos_state
            else sorted(cfg["repos"])
        )
        if service:
            if service not in cfg["repos"]:
                raise ValueError(f"Сервис «{service}» не найден в workspace.json.")
            candidates = [service]
        targets = []
        for name in candidates:
            info = cfg["repos"][name]
            wt_path = ws.repo_worktree_path(root, cfg, name)
            cwd = wt_path if wt_path.is_dir() else Path(info["main_path"])
            det = ws.detect_repo_kind(cwd, info.get("kind"))
            if service or det["is_frontend"]:
                targets.append({
                    "name": name,
                    "cwd": cwd,
                    "main_path": Path(info["main_path"]),
                    "ws_entry": info,
                })
        if not targets:
            raise ValueError(
                "Среди затронутых репозиториев не найдено фронтовых сервисов. "
                "Укажи имя сервиса явно (`FLOW preview <service>`) или задай `--kind frontend`."
            )
        return targets

    main_path = ws.main_checkout(root)
    return [{
        "name": service or root.name,
        "cwd": root,
        "main_path": main_path,
        "ws_entry": None,
    }]


def _maybe_symlink_node_modules(cwd: Path, main_path: Path) -> bool:
    """Temporarily symlink node_modules from main checkout into worktree if missing and package.json exists."""
    if not (cwd / "package.json").is_file():
        return False
    wt_nm = cwd / "node_modules"
    main_nm = main_path / "node_modules"
    if wt_nm.exists() or wt_nm.is_symlink() or cwd.resolve() == main_path.resolve():
        return False
    if not main_nm.is_dir():
        return False
    wt_nm.symlink_to(main_nm, target_is_directory=True)
    return True


def _open_in_orca_browser(root: Path, url: str, existing_page_id: str | None = None) -> tuple[bool, str | None, str | None]:
    """Open or navigate to `url` in Orca's embedded browser for `root` worktree."""
    try:
        exe = orca_executable()
        wt = orca_json(exe, root, "worktree", "show", "--worktree", f"path:{root}")["worktree"]
        selector = "id:" + wt["id"]
        if existing_page_id:
            try:
                orca_json(exe, root, "browser", "goto", "--page", existing_page_id, "--url", url, "--worktree", selector)
                return True, existing_page_id, None
            except ValueError:
                pass
        created = orca_json(exe, root, "browser", "tab", "create", "--url", url, "--worktree", selector)
        page_id = (
            created.get("browserPageId")
            or (created.get("tab") or {}).get("browserPageId")
            or created.get("pageId")
            or created.get("id")
        )
        return True, str(page_id) if page_id else None, None
    except ValueError as err:
        return False, None, str(err)


def _stop_entry(entry: dict) -> dict:
    pid = entry.get("pid")
    pgid = entry.get("pgid") or pid
    was_running = _pid_alive(pid)
    if was_running and isinstance(pgid, int) and pgid > 0:
        for sig, wait in ((signal.SIGTERM, 2.0), (signal.SIGKILL, 0.5)):
            try:
                os.killpg(pgid, sig)
            except ProcessLookupError:
                break
            except PermissionError:
                try:
                    os.kill(pid, sig)
                except OSError:
                    break
            deadline = time.monotonic() + wait
            while time.monotonic() < deadline and _pid_alive(pid):
                time.sleep(0.05)
            if not _pid_alive(pid):
                break
    proc = _ACTIVE_PROCS.pop(pid, None) if isinstance(pid, int) else None
    if proc is not None:
        try:
            proc.wait(timeout=0.5)
        except subprocess.TimeoutExpired:
            pass
    removed_symlink = False
    if entry.get("symlinked_node_modules") and entry.get("cwd"):
        nm = Path(entry["cwd"]) / "node_modules"
        if nm.is_symlink():
            nm.unlink()
            removed_symlink = True
    return {
        "stopped": was_running,
        "removed_symlink": removed_symlink,
        "url": entry.get("url"),
    }


def start(root: Path, slug: str, state: dict, *, service: str | None = None, open_browser: bool = True) -> dict:
    """Start (or reuse) local preview server(s) for frontend target(s) and open in Orca browser."""
    root = Path(root).resolve()
    targets = _resolve_targets(root, state, service=service)
    preview_state = load_preview_state(root, slug)
    services_map = preview_state.setdefault("services", {})
    results = {}

    for target in targets:
        name = target["name"]
        cwd = Path(target["cwd"]).resolve()
        existing = services_map.get(name)
        if isinstance(existing, dict) and _pid_alive(existing.get("pid")) and existing.get("url") and _url_responds(existing["url"]):
            opened, page_id, browser_err = (
                _open_in_orca_browser(root, existing["url"], existing.get("browser_page_id"))
                if open_browser else (False, existing.get("browser_page_id"), None)
            )
            if page_id:
                existing["browser_page_id"] = page_id
            results[name] = {
                "reused": True,
                "url": existing["url"],
                "pid": existing["pid"],
                "cwd": str(cwd),
                "command": existing.get("command"),
                "browser_opened": opened,
                "browser_page_id": page_id,
                **({"browser_error": browser_err} if browser_err else {}),
            }
            continue
        if isinstance(existing, dict):
            _stop_entry(existing)
            services_map.pop(name, None)

        port = _pick_free_port()
        cmd, default_url, timeout = resolve_preview_command(cwd, port, ws_entry=target.get("ws_entry"))
        symlinked = _maybe_symlink_node_modules(cwd, Path(target["main_path"]))
        log_path = _log_file(root, slug, name)
        log_path.parent.mkdir(parents=True, exist_ok=True)
        env = os.environ.copy()
        env["PORT"] = str(port)
        env["HOST"] = "127.0.0.1"
        env["BROWSER"] = "none"

        log_fh = log_path.open("w+", encoding="utf-8")
        try:
            proc = subprocess.Popen(
                cmd,
                cwd=cwd,
                shell=True,
                env=env,
                stdout=log_fh,
                stderr=subprocess.STDOUT,
                stdin=subprocess.DEVNULL,
                start_new_session=True,
            )
            _ACTIVE_PROCS[proc.pid] = proc
        except Exception:
            log_fh.close()
            if symlinked and (cwd / "node_modules").is_symlink():
                (cwd / "node_modules").unlink()
            raise

        detected_url = default_url
        ready = False
        deadline = time.monotonic() + max(timeout, 2)
        try:
            while time.monotonic() < deadline:
                if proc.poll() is not None:
                    break
                log_text = log_path.read_text(encoding="utf-8", errors="replace") if log_path.is_file() else ""
                match = URL_RE.search(log_text)
                if match:
                    detected_url = _normalize_url(match.group(0))
                if _url_responds(detected_url) or (detected_url != default_url and _url_responds(default_url)):
                    if not _url_responds(detected_url) and _url_responds(default_url):
                        detected_url = default_url
                    ready = True
                    break
                time.sleep(0.2)
        finally:
            log_fh.close()

        if not ready:
            tail = ""
            if log_path.is_file():
                tail = "\n".join(log_path.read_text(encoding="utf-8", errors="replace").splitlines()[-20:])
            _stop_entry({"pid": proc.pid, "pgid": proc.pid, "cwd": str(cwd), "symlinked_node_modules": symlinked})
            raise ValueError(
                f"Превью для «{name}» не запустилось за {timeout}с ({cmd}).\nЛог:\n{tail or '(пусто)'}"
            )

        opened, page_id, browser_err = (
            _open_in_orca_browser(root, detected_url) if open_browser else (False, None, None)
        )
        services_map[name] = {
            "pid": proc.pid,
            "pgid": proc.pid,
            "port": port,
            "url": detected_url,
            "command": cmd,
            "cwd": str(cwd),
            "log": str(log_path),
            "symlinked_node_modules": symlinked,
            "browser_page_id": page_id,
        }
        results[name] = {
            "reused": False,
            "url": detected_url,
            "pid": proc.pid,
            "cwd": str(cwd),
            "command": cmd,
            "symlinked_node_modules": symlinked,
            "browser_opened": opened,
            "browser_page_id": page_id,
            **({"browser_error": browser_err} if browser_err else {}),
        }

    _save_preview_state(root, slug, preview_state)
    return {"slug": slug, "previews": results}


def stop(root: Path, slug: str, *, service: str | None = None) -> dict:
    """Stop running preview server(s) and remove temporary node_modules symlinks."""
    root = Path(root).resolve()
    if _git_dir(root) is None:
        return {"slug": slug, "stopped": {}}
    preview_state = load_preview_state(root, slug)
    services_map = preview_state.get("services") or {}
    names = [service] if service else list(services_map)
    stopped = {}
    for name in names:
        entry = services_map.pop(name, None)
        if isinstance(entry, dict):
            stopped[name] = _stop_entry(entry)
    _save_preview_state(root, slug, preview_state)
    return {"slug": slug, "stopped": stopped}


def stop_all(root: Path) -> dict:
    """Stop every preview associated with this worktree's git dir (used before cleanup)."""
    root = Path(root).resolve()
    git_dir = _git_dir(root)
    if git_dir is None:
        return {}
    stopped = {}
    for state_file in sorted(git_dir.glob("orca-preview-*.json")):
        slug = state_file.stem.removeprefix("orca-preview-")
        res = stop(root, slug)
        if res.get("stopped"):
            stopped[slug] = res["stopped"]
    return stopped


def status(root: Path, slug: str) -> dict:
    """Return currently running previews, pruning dead entries."""
    root = Path(root).resolve()
    if _git_dir(root) is None:
        return {}
    preview_state = load_preview_state(root, slug)
    services_map = preview_state.get("services") or {}
    alive = {}
    changed = False
    for name, entry in list(services_map.items()):
        if isinstance(entry, dict) and _pid_alive(entry.get("pid")):
            alive[name] = {"url": entry.get("url"), "pid": entry.get("pid"), "browser_page_id": entry.get("browser_page_id")}
        else:
            if isinstance(entry, dict):
                _stop_entry(entry)
            services_map.pop(name, None)
            changed = True
    if changed:
        _save_preview_state(root, slug, preview_state)
    return alive
