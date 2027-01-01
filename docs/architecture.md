# Архитектура Go-движка `yah`

`yah` написан на чистой стандартной библиотеке Go (0 внешних зависимостей, встроенные `.md`-шаблоны через `//go:embed`). В целевых проектах нет `.py`-файлов и не требуется установленный Python.

## Как устроен движок

- **Тонкое ядро + DI-плагины (`internal/core`, `internal/plugins`):** стейт-машина `internal/flow` работает через общий `RepoScope` (single-repo и multi-repo без дублирования) и типизированную шину `HookBus` (`BeforeTransition`, `ValidateDone`, `AfterTransition`, `PrepareDispatch`, `PromptStatic`, `PromptDynamic`, `BeforeFinish`, `AfterFinish`, `AfterCleanup`). Подробнее: [Плагины и хуки](plugins-and-hooks.md).
- **Параллельные multi-repo проверки:** `secrets`, `writezones`, `routine_checks` и `git merge-tree` в `finish-plan` выполняются параллельно по затронутым репозиториям.
- **Prefix Prompt Cache:** сборка промптов разделена на неизменный `Static Prefix` (скиллы, `role-*.md` без подстановки `<slug>`, шаблоны `feature.md`, активные доменные паки `packs/*.md`, компактные `SKILL.md` активных паков через `core.PackSkill` без `references/`, каталог внешних коннекторов для роли) и `Dynamic Tail` (`slug`, ветка, `HEAD`, команды, multi-repo контекст, задача).
- **Fresh-context для Builder:** на 2-м и 3-м раунде `FLOW fix` по умолчанию запускается чистая сессия Builder (`Builder · <slug> (round-N)`) с прогретым static prefix и компактным handoff (`review.md` + `git diff --stat`). Переопределяется флагами `--fresh` / `--reuse` или полем `fresh_builder_on_fix` (`auto` | `always` | `never`) в `.yah.json`.
- **Контроль `fs-observation`:** в multi-repo (или везде при `"fs_observation": "always"`) проверяет наличие и реальность путей в разделе `## Проверенные файлы и контракты` в `implementation.md`.
- **`EditGuard` на приватном `git index` (`write-tree`):** отслеживает ручные правки пользователя между этапами по всему `RepoScope` без изменения ветки, staging area или stash и передаёт агенту в `PromptDynamic` заметку «учитывай и не откатывай».
- **Role-aware git-гардрейлы:** чистый `bash` `pre-commit` (~5 мс) блокирует прямые коммиты в защищённые ветки и любые коммиты во время активного этапа `reviewing`.
- **Диагностика (`yah dump`) и `core.Redact`:** сбор `.tar.gz` архива состояния фичи с 3-слойным маскированием секретов (env/`.env*`, приватные ключи, `Authorization`, пароли в URL, токены).

## Структура пакетов

```text
cmd/
├── yah/                # CLI-роутер и Composition Root
├── buildversion/       # Расчёт локальной RC/dev версии из Git для install.sh и install.ps1
└── changelog/          # Валидация и сборка фрагментов .changes/unreleased/*.md в CHANGELOG.md
internal/
├── architecture_test.go # AST-проверка границ слоёв и запрета прямого exec.Command("git")
├── core/               # DI-контейнер (Context), Runtime/Capabilities, HookBus, Plugin, RepoScope, GitRunner, OrcaClient, StateStore, GateConfig, Redact
├── agentrt/            # Адаптеры рантаймов (orca, opencode, codex, claude, manual) и автодетектор Resolve
├── ext/                # Универсальные внешние коннекторы (exec, http, mcp, secrets, trust, policy, publication)
├── flow/               # Тонкая стейт-машина переходов (только через RepoScope и HookBus)
├── role/               # Выбор моделей/квот/фолбэка, snapshot, 2-фазная сборка промпта и запуск чатов
├── workspace/          # workspace.json, WorkspaceRepoScope, автоопределение доменных паков, register/sync/unregister/migrate
├── worktree/           # Подготовка worktree, .worktreeinclude и очистка disposable gitignored-кэшей
├── finish/             # Параллельный git merge-tree (finish-plan), merge, публикация PR/MR и cleanup
├── preview/            # Dev-сервер, встроенный HTTP-сервер статики и Orca browser
├── guardrails/         # Чистый bash pre-commit (protected branches + reviewing) и pre-push
├── ask/                # Интерактивные диалоги macOS (osascript с argv)
├── council/            # Параллельный read-only консилиум моделей с обезличенной подачей и линзами
├── slop/               # Детектор текстового AI-slop
├── dump/               # Сбор диагностических .tar.gz архивов фичи с маскированием секретов (core.Redact)
├── usage/              # Подсчёт токенов и cache hit % по задаче (Antigravity, Codex, Claude Code, OpenCode + история yah-metrics.jsonl)
├── templates/          # //go:embed шаблонов .md/.yaml и previous-workflow.txt
├── installer/          # Общее ядро установки/синхронизации (ApplyBaseLayer, ApplySyncUpgrade на json.RawMessage), автокоммит
├── updater/            # Самообновление бинарника yah update из GitHub Releases (macOS / Linux / Windows)
├── wizard/             # Компактный интерактивный мастер yah install (карточка автодетекта + выборочные опции) и дельта-мастер yah sync
└── plugins/            # Встроенные DI-плагины (writezones, editguard, secrets, gitpolicy, projectgates, reviewpolicy, fsobservation, previewlifecycle, telemetry, promptcore, extctx, domainpacks, workspacectx, freshcontext)
```

## Разработка и тестирование

```bash
go vet ./...
go test -race ./...
```
