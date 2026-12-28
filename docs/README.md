# Документация `agent-flow`

## Основы и настройка

- [Рантаймы и справочник CLI](runtimes.md) — `orca`, `opencode`, `codex`, `claude`, `manual`, матрица возможностей и все подкоманды `agent-flow`.
- [Жизненный цикл фичи (`FLOW`, `sync` и `finish`)](lifecycle.md) — роли, этапы фичи, `FLOW sync` (`merge`/`rebase`) и `FLOW finish` (`local-merge` / `manual` / `pr`).
- [GitFlow, тикеты и Git-хуки](gitflow.md) — секция `git` в `.agent-flow.json`, шаблоны веток/коммитов и bash git-гардрейлы.
- [Multi-repo режим (`--workspace`)](multi-repo.md) — инициализация `workspace.json`, регистрация сервисов, работа со 100+ репозиториями.
- [Миграция старого или собственного харнесса](migration.md) — `agent-flow migrate`, `--plan`/`--apply`, перенос правил и хуков.

## Внешние коннекторы (`agent-flow ext`)

- [Общий обзор коннекторов, секретов, доверия и публикации](connectors.md)
- [HTTP-коннекторы (`kind: "http"`)](connectors/http.md) — декларативные REST API, `auth`, `actions`, `body_template`, публикация GitHub/GitLab.
- [Exec-коннекторы (`kind: "exec"`)](connectors/exec.md) — CLI-обёртки и скрипты, stdin/stdout контракт, `AUTH_EXPIRED`, `trust_files`.
- [MCP-коннекторы (`kind: "mcp"`)](connectors/mcp.md) — `stdio`, Streamable HTTP и legacy SSE, кэш инструментов, `ping` и batch-ответы.

## Расширение и архитектура

- [Плагины и хуки](plugins-and-hooks.md) — проектные shell-хуки в `.agent-flow.json` и встроенные Go DI-плагины на `core.HookBus`.
- [Архитектура Go-движка](architecture.md) — структура пакетов, `RepoScope`, Prefix Prompt Cache, Fresh-context Builder и `fs-observation`.
