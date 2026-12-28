# agent-flow (AI Harness)

Мультирантаймовый харнесс для четырёх ролей поверх практик [Мэтта Покока](https://github.com/mattpocock/skills) с единым нативным Go-движком **`agent-flow`** (чистая стандартная библиотека Go, 0 внешних зависимостей, встроенные `.md`-шаблоны через `//go:embed`). В целевых проектах **нет ни одного `.py`-файла** и не требуется установленный Python.

- **Тонкое ядро + DI + плагины (`internal/core`, `internal/plugins`):** стейт-машина `internal/flow` работает поверх унифицированного `RepoScope` (single-repo и multi-repo без дублирования) и типизированной шины `HookBus` (`BeforeTransition`, `ValidateDone`, `AfterTransition`, `PrepareDispatch`, `PromptStatic`, `PromptDynamic`, `BeforeFinish`, `AfterFinish`, `AfterCleanup`).
- **Параллельные multi-repo проверки:** `secrets`, `writezones`, `routine_checks` и `git merge-tree` в `finish-plan` выполняются параллельно по затронутым репозиториям.
- **Prefix Prompt Cache:** сборка промптов разделена на неизменный `Static Prefix` (скиллы, `role-*.md` без подстановки `<slug>`, шаблоны `feature.md`, `ui-design/SKILL.md`) и `Dynamic Tail` (`slug`, ветка, `HEAD`, команды, multi-repo контекст, задача).
- **Fresh-context для Builder:** на 2-м и 3-м раунде `FLOW fix` по умолчанию запускается чистая сессия Builder (`Builder · <slug> (round-N)`) с прогретым static prefix и компактным handoff (`review.md` + `git diff --stat`). Переопределяется флагами `--fresh` / `--reuse` или полем `fresh_builder_on_fix` (`auto` | `always` | `never`) в `.agent-flow.json`.
- **Контроль `fs-observation`:** в multi-repo (или везде при `"fs_observation": "always"`) проверяет наличие и реальность путей в разделе `## Проверенные файлы и контракты` в `implementation.md`.
- **Language-agnostic проектные shell-хуки:** внешние скрипты на любом языке (bash, Go, Python, Node, Rust) подключаются в `.agent-flow.json` с JSON-событием в `stdin`, exit code и опциональным JSON в `stdout` (`{"warnings": [...], "prompt_append": "..."}`).
- **Role-aware git-гардрейлы:** чистый `bash` `pre-commit` (~5 мс) блокирует прямые коммиты в защищённые ветки (`main`/`master`/`default_branch`) **и** любые коммиты во время активного этапа `reviewing` (`AGENT_FLOW_ALLOW_MAIN_COMMIT=1` / `AGENT_FLOW_ALLOW_REVIEW_COMMIT=1` / `AGENT_FLOW_ALLOW_PUSH=1`).
- **`EditGuard` на приватном `git index` (`write-tree`):** отслеживает ручные правки пользователя между этапами по всему `RepoScope` без изменения ветки, staging area или stash и передаёт агенту в `PromptDynamic` заметку «учитывай и не откатывай».
- **Реестр `dismissed` замечаний (`FLOW dismiss`):** позволяет пометить спорное замечание ревью как принятое к сведению — оно исключается из `RepeatedRejection` и передаётся в `PromptDynamic` для Reviewer (не поднимать повторно) и Builder на `fixing` (не исправлять).
- **`.worktreeinclude` и `agent-flow dump`:** автоматический перенос локальных некоммитимых файлов (`.env.local`, `local.properties`, `*.keystore`) в новые worktree с безопасной очисткой нетронутых копий + 1-командный сбор диагностического `.tar.gz` архива с 3-слойным маскированием секретов (`core.Redact`).

## Установка

Открой Git-проект в Orca и вызови установщик. Для сборки бинарника `agent-flow` в `~/.local/bin/agent-flow` нужен Go 1.24+.

```bash
# Интерактивный мастер настройки (single/multi-repo, рантайм, живой список моделей с поиском, политики, git-хуки):
bash /путь/к/ai-harness/install.sh -i
# или после установки бинарника:
agent-flow setup [путь-к-проекту]
agent-flow install [путь-к-проекту] -i

# Неинтерактивная установка (для скриптов/CI):
bash /путь/к/ai-harness/install.sh /путь/к/репозиторию [--profile minimal|standard|full] [--with-hooks] [--workspace] [--no-commit]

# Только собрать/обновить глобальный бинарник ~/.local/bin/agent-flow:
bash /путь/к/ai-harness/install.sh --build-only
```

Установщик добавит только `.agents/skills/` и `.md`-инструкции в `docs/agent-workflow/`, сохраняя существующий `AGENTS.md`, при обновлении со старой Python-версии аккуратно удалит нетронутые устаревшие `.py`-файлы (не трогая изменённые вручную) и автоматически закоммитит только управляемые файлы харнесса (`--no-commit` отключает автокоммит).

## Перенос старого или собственного харнесса

В терминале проекта с установленным бинарником запусти одну команду. Её можно использовать ещё до установки шаблонов.

```bash
agent-flow migrate
```

В Orca откроется чат «Миграция · имя проекта». В Codex, Claude Code и OpenCode разговор продолжится в терминале. Первое сообщение уже отправлено. Помощник сам изучит правила и предложит план. Дальше отвечай в том же чате. Например, так выглядит обсуждение для проекта с проверкой API.

> **Помощник** — Нашёл правила Cursor и проверку совместимости API перед ревью. Предлагаю перенести правила в AGENTS.md, а проверку подключить к сдаче работы Builder. Оставить её обязательной для всех изменений?
>
> **Ты** — Только для изменений в api/. И сохрани текущие Git-хуки.
>
> **Помощник** — Сохраню Git-хуки. Добавлю проверку для api/ и протестирую её на совместимом и несовместимом изменениях. Применить план?
>
> **Ты** — Да.

После согласования помощник сам применит план, адаптирует скиллы, напишет нужные проектные хуки и покажет результаты проверок. Если шаблоны уже установлены и ты в чате агента, достаточно написать [`$migrate`](internal/templates/files/.agents/skills/migrate/SKILL.md) прямо там.

<details>
<summary>Параметры и автоматизация</summary>

- С `--runtime` можно выбрать рантайм. В `manual` CLI покажет готовое сообщение для чата. Вне интерактивного терминала без явного `--runtime` команда выводит JSON-план. Для скриптов используй `--plan`, он всегда работает локально без запуска агента. Флаг `--prompt` печатает служебную инструкцию для агента.
- По умолчанию источник и цель совпадают. С `--from` укажи каталог исходного проекта. В `review` перечислены найденные файлы для разбора, включая инструкции, документацию и ADR (`docs/`, `adr/`, `decisions/`), скиллы, хуки, скрипты и CI. В `missing_setup` отмечено, чего не хватает для полного перехода на FLOW (`agents_entrypoint`, `ARCHITECTURE.md`, `DESIGN.md`, `routine_checks`, `runtime`, `git_policy`, `git_hooks`, `workspace.json`). Содержимое команд в отчёт не попадает. До применения проверь их в исходном файле.
- CLI ищет по порядку `.orca-gates.json`, `docs/agent-workflow/gates.json`, `.orca-flow.json`, `.agent-flow.json`, `docs/agent-workflow/config.json`. Из первого найденного переносит совместимые `routine_checks`, `timeout_seconds`, `preview_command`, `preview_url`, `preview_ready_timeout`. Добавляет только отсутствующие поля в активный конфиг цели или создаёт `.agent-flow.json`. Исходные конфиги остаются на месте. Нестандартные поля, хуки, документацию/ADR и донастройку `missing_setup` разбирает агент.
- Для применения повтори команду с теми же путями и профилем, заменив `--plan` на `--apply` со значением `fingerprint`. CLI пересчитает план. Конфликты шаблонов или изменение запланированных операций остановят запись. Как при установке, существующий AGENTS.md сохраняется, а неизменённые старые Python-скрипты удаляются по контрольным суммам. Сохрани локальные правки перед применением.
- Для кастомного multi-repo контейнера без `workspace.json` укажи `--workspace` (выбирает профиль `full` и помогает инициализировать `workspace.json` + зарегистрировать сервисы). Отдельные сервисы мигрируются через `--config-only`. У команды `workspace migrate` другая задача — подключить single-repo к уже созданному workspace.

</details>

## Единый CLI `agent-flow`

| Подкоманда | Назначение |
|---|---|
| `agent-flow flow <slug> <action> [arg] [--fresh\|--reuse] [--reason ...] [--clear] [--runtime ...]` | Стейт-машина фичи (`status`, `proposal`, `build`, `approve`, `fix`, `recheck`, `dismiss`, `sync`, `fallback`, `preview`, `preview-stop`, `done`, `blocked`, `cancel`, `finish-plan`, `finish`, `cleanup`) |
| `agent-flow role <role> <slug> [флаги] [--runtime ...]` | Запуск/продолжение чата роли (`researcher`, `planner`, `builder`, `reviewer`) в активном рантайме |
| `agent-flow worktree <repo> <slug> [флаги] [--runtime ...]` | Создание или поиск общего Git worktree фичи (через Orca или чистый `git worktree`, с автокопированием локальных файлов по `.worktreeinclude`) |
| `agent-flow runtime [--runtime ...]` | Показывает активный рантайм, установленные адаптеры и матрицу `Capabilities` |
| `agent-flow gates install-hooks [--only-current] \| check <base> [end]` | Установка bash git-гардрейлов и ручной прогон гейтов |
| `agent-flow workspace init \| register \| unregister \| sync \| list \| status \| find \| info \| grep \| read \| ls \| fetch \| mount \| migrate ...` | Управление multi-repo контейнером (`workspace.json`) и чистое реалтайм-чтение/разведка (100+ репо, без зависимости от грязного `MainPath`) |
| `agent-flow preview start \| stop \| status \| serve ...` | Локальный dev-сервер (плюс встроенный HTTP-сервер статики) и вкладка Orca Browser |
| `agent-flow ask [--confirm spec\|review\|sync\|finish] ...` | Системный диалог macOS при отсутствии встроенной формы |
| `agent-flow slop-check <files...>` | Локальный детектор текстового AI-slop (RU/EN) |
| `agent-flow dump <slug> [--with-artifacts] [-o path]` | Сбор диагностического `.tar.gz` архива фичи с автоматическим маскированием секретов |
| `agent-flow install [target] [-i] [флаги]` | Установка/обновление встроенных `.md`-шаблонов по профилям (или интерактивный мастер с `-i`) |
| `agent-flow migrate` | Открыть чат с помощником по миграции |
| `agent-flow setup [target]` | Интерактивный мастер: single/multi-repo, профиль, рантайм, живой выбор моделей и `effort` по ролям, политики, `.agent-flow.json` |
| `agent-flow models [--runtime ...]` | Живой список доступных моделей на машине (`orca agent models` / `opencode models`) |

## Рантаймы (`--runtime`): Orca, OpenCode CLI, Codex CLI, Claude Code CLI и Manual

Базовое ядро (`flow`, `RepoScope`, все 13 DI-плагинов, Prompt Cache, `fresh-context`, `fs-observation`, `editguard`, гейты и `finish`) **не зависит от Orca**. Уникальные возможности каждой среды изолированы в её адаптере [internal/agentrt](internal/agentrt/resolve.go) через декларацию `Capabilities`:

| Рантайм | Worktree | Запуск ролей (`Builder`/`Reviewer`) | Превью | Уникальные плюсы (только в этом рантайме) |
|---|---|---|---|---|
| `orca` | `orca worktree` (UI-сайдбар) | Живые чаты (`agent launch`/`send`), авто-пуш Planner | Встроенный Orca Browser | Мультипровайдерные квоты (`orca account list`), авто-фолбэк моделей, живые вкладки чатов |
| `opencode` | Чистый `git worktree` | `opencode run --format json --title ... --file ... [--session] [--auto]` | Системный браузер / URL | Нативные сессии OpenCode (`--session`), `--auto`, `--model provider/model` |
| `codex` | Чистый `git worktree` | `codex exec --json -` / `codex exec resume <id> -` | Системный браузер / URL | Нативный headless sandbox Codex и `exec resume` |
| `claude` | Чистый `git worktree` | `claude -p --output-format json [--resume] [--permission-mode acceptEdits]` | Системный браузер / URL | Нативный `-p` headless и `--resume` Claude Code |
| `manual` | Чистый `git worktree` | Сохраняет готовый промпт в `.git/orca-<slug>-<role>-prompt.md` и отдаёт JSON | Системный браузер / URL | 0 внешних зависимостей — работает в любой IDE, субагенте (Cursor, Windsurf, OpenCode TUI) или CI |

Выбор рантайма (по приоритету): `--runtime <name>` → переменная `AGENT_FLOW_RUNTIME` → `"runtime"` в `.agent-flow.json` → автоопределение (`ORCA_TERMINAL_HANDLE` → `orca`, `OPENCODE` → `opencode`, `CLAUDECODE` → `claude`, `CODEX_THREAD_ID`/`CODEX_SANDBOX` → `codex`, иначе первый доступный CLI или `manual`). Для CLI-рантаймов можно задать модели ролей через `"runtime_models": {"builder": "...", "reviewer": "..."}` в `.agent-flow.json`.

Проверить активный рантайм и доступные возможности:

```bash
agent-flow runtime
agent-flow runtime --runtime opencode
```

## Оркестратор основной ветки (`main`)

Если начать обычный диалог в основной ветке (`main`) без вызова роли, правило в [AGENTS.md](internal/templates/files/AGENTS.md) включает режим **Оркестратора** ([role-orchestrator.md](internal/templates/files/docs/agent-workflow/role-orchestrator.md); также `$orchestrator`):

- на `main` агент **не правит код и не коммитит** — обсуждает идеи, читает код и архитектуру;
- сам распознаёт фронтенд (по `docs/workspace-services.md`, `DESIGN.md` или UI-стеку) и предлагает фронтовые варианты;
- перед запуском задачи **всегда открывает интерактивное окно подтверждения** с выбором режима (`Planner`, `Planner --quick`, `Researcher`, UI-аудит) и переносит сжатый бриф принятых решений.

## Одна фича и модели ролей

1. Вызови `$planner Добавь экспорт результатов в CSV` (для мелкой задачи — `$planner --quick ...`; для отдельного исследования — `$researcher ...`).
2. В форме Planner выбери «Согласовать и запустить» для спеки, затем после отчёта Builder — «Передать на ревью» (для UI-фич доступна кнопка «Открыть превью в браузере» через `FLOW preview`).
3. Planner координирует Reviewer и до трёх раундов исправлений (`FLOW fix` на 2-м и 3-м раунде автоматически открывает чистую сессию Builder с компактным handoff).
4. После приёмки Planner показывает `FLOW finish-plan` и запрашивает подтверждение выбранного режима завершения. Для синхронизации с основной веткой используется `FLOW sync`.

У каждой роли задана цепочка моделей и квотный фолбэк (`orca account list`) — подробнее в [models.md](internal/templates/files/docs/agent-workflow/models.md) и [role-planner.md](internal/templates/files/docs/agent-workflow/role-planner.md).

## GitFlow, тикеты и завершение фичи

Базовые настройки доступны в `agent-flow setup`. Для точной настройки добавь секцию `git` в отслеживаемый файл `.agent-flow.json` проекта. Пример для команды с веткой `develop` и задачами вида `APP-42`:

```json
{
  "git": {
    "default_branch": "develop",
    "protected_branches": ["release/*"],
    "remote": "origin",
    "fetch_before_branch": true,
    "branch_template": "feature/{ticket}-{slug}",
    "branch_pattern": "^(feature|fix)/{ticket}-[a-z0-9-]+$",
    "ticket_pattern": "[A-Z]+-[0-9]+",
    "require_ticket_in_branch": true,
    "require_ticket_in_commit": true,
    "commit_preset": "conventional",
    "commit_example": "feat(export): [APP-42] add CSV download",
    "push_policy": "feature-only",
    "sync_strategy": "merge",
    "finish_mode": "pr",
    "merge_strategy": "no-ff",
    "merge_message_template": "chore: [{ticket}] merge {branch} into {default_branch}",
    "artifacts_commit_message": "docs: [{ticket}] record {slug} artifacts",
    "commit_artifacts": "local-only",
    "pr": {
      "provider": "auto",
      "title_template": "feat({slug}): [{ticket}] {title}",
      "draft": false,
      "labels": [],
      "reviewers": [],
      "squash": true,
      "delete_branch": true,
      "auto_merge": false
    },
    "rules_note": "Релизы идут через отдельный MR."
  }
}
```

```bash
agent-flow gates install-hooks
echo 'Добавить экспорт CSV' | agent-flow role planner csv-export --ticket APP-42
# Или только создать worktree
agent-flow worktree . csv-export --ticket APP-42
```

Обе команды используют `feature/APP-42-csv-export`. Явные `--branch` и `--base` имеют приоритет. По умолчанию перед созданием новой ветки выполняется fetch, если настроен remote. При отставании локальной ветки используется полученный SHA, основной checkout остаётся без изменений. Ошибка fetch останавливает запуск. Для автономной работы задай `fetch_before_branch: false`. Перед локальным завершением актуализируй основной checkout, если он ещё не содержит базу фичи.

ID сохраняется в состоянии фичи. Без флага Planner может взять его из поля `- Тикет — APP-42` в spec.md или из имени ветки по `ticket_pattern`. Для создания ветки с ID передавай его сразу. `FLOW done` и `agent-flow gates check BASE [END]` проверяют заголовки всех коммитов диапазона, кроме merge-коммитов. Свой regex `commit_pattern` имеет приоритет над пресетом. Можно использовать `{ticket}` в обоих regex. Нативный commit-msg не устанавливается.

После изменения правил переустанови хуки. pre-commit защищает main, master, основную ветку и дополнительные шаблоны с `*` и `?`. pre-push поддерживает `deny` (по умолчанию), `feature-only` (только незащищённые ветки) и `allow` (без ограничений push). Для ручного исключения есть `AGENT_FLOW_ALLOW_PUSH=1`. Пользовательские хуки сохраняются. Локальные хуки можно обойти, поэтому обязательные ограничения закрепляй также на сервере.

### Как работает FLOW sync

Допустим, от общей базы B разработчик сделал F1 и F2, а в develop появился D. После подтверждения FLOW фиксирует SHA базы D и передаёт Builder команду для каждого затронутого репозитория.

| sync_strategy | Действие Builder | Результат |
| --- | --- | --- |
| `merge` (по умолчанию) | `git merge D` | F2 и D должны быть предками результата. После проверок возвращается `accepted`. |
| `rebase` | `git rebase D` | Получается D → F1′ → F2′. FLOW проверяет линейность и наличие D, сбрасывает прежнее одобрение и возвращает `ready`. Перед завершением нужен `FLOW approve НОВЫЙ_SHA` и новое ревью. |

Исходный SHA в analysis.md и implementation.md сохраняется. Новый диапазон ревью берётся из состояния FLOW. Если ветка опубликована, после rebase обычный push может быть отклонён. FLOW не выполняет force push.

### Что делает FLOW finish

Сначала покажи пользователю `FLOW finish-plan`. Только после подтверждения выполни `FLOW finish FINGERPRINT`. Изменение плана требует нового согласия.

- `local-merge` (по умолчанию) сливает локально в `default_branch` (по умолчанию main) без push. `merge_strategy` принимает `no-ff`, `ff-only` или `squash`. После squash очистка сохраняет локальную ветку.
- `manual` выводит команды для пользователя и оставляет worktree в состоянии `prepared`.
- `pr` публикует проверенный SHA и создаёт GitHub PR или GitLab MR с текстом summary.md в описании. Проверь содержимое перед подтверждением. Нужны разрешённый push, актуальная remote-tracking ветка и авторизованный `gh` или `glab`. Для своего сервера задай `pr.provider` явно (`github` или `gitlab`). Заголовок использует первую строку summary.md. Повторный запуск после ошибки переиспользует открытый запрос для той же пары веток. Ссылки доступны в `pr_urls`, стадия — `pr_open`. Worktree сохраняется. Явный `FLOW cleanup SOURCE` требует чистого дерева и сохраняет локальные ветки.

GitLab принимает `squash` и `delete_branch` при создании MR. Для GitHub эти параметры передаются при `auto_merge: true`, иначе выбери их при ручном слиянии. Автослияние может произойти сразу, если условия уже выполнены. Оно несовместимо с `draft: true`.

В multi-repo ветки интеграции задаёт workspace.json. Сервис наследует настройки workspace и может переопределять шаблон ветки, проверки, remote и параметры PR. Стратегия sync и режим завершения общие. Запросы открываются для изменённых репозиториев. При `commit_artifacts: "local-only"` записи docs/features коммитятся в ветку корневого репозитория workspace, в сервисы они не копируются. В single-repo этот режим коммитит записи только для локального слияния. Другие значения — `always` и `never`. Незакоммиченные записи блокируют очистку до сохранения.

## Конфигурация `.agent-flow.json` и внешние shell-хуки

Создай `.agent-flow.json` в корне проекта (или сервиса в multi-repo):

```json
{
  "routine_checks": ["go test ./...", "npm run typecheck"],
  "timeout_seconds": 120,
  "fresh_builder_on_fix": "auto",
  "fs_observation": "workspace",
  "hooks": {
    "validate_done": [
      {
        "matcher": "builder",
        "command": "./scripts/check-migrations.sh",
        "timeout": 30
      }
    ],
    "after_transition": [
      {
        "matcher": "accepted|merged",
        "command": "./scripts/notify.sh",
        "on_error": "warn"
      }
    ],
    "prompt_dynamic": [
      {
        "matcher": "builder|reviewer",
        "command": "./scripts/inject-context.sh"
      }
    ]
  }
}
```

- **Контракт внешних хуков (на любом языке):** событие приходит JSON-ом в `stdin` (`event`, `slug`, `action`, `stage`, `next_stage`, `role`, `root`, `repos`, `base_sha`, `end_sha`, `fixes`, `verdict`).
- `exit 0` — ок; опциональный JSON в `stdout` `{"warnings": [...], "prompt_append": "..."}` позволяет передавать предупреждения и динамический контекст в промпт.
- `exit != 0` — блокирует переход (если не указано `"on_error": "warn"`), хвост `stderr` возвращается агенту.

## Multi-repo режим (`--workspace`)

```bash
# 1. Инициализировать пустой контейнер workspace (автоматически ставит профиль full):
mkdir -p agent-harness && git -C agent-harness init -b main
agent-flow install ./agent-harness --workspace --with-hooks

# 2. Зарегистрировать сервисы:
agent-flow install ./agent-harness --register ./movie-api --with-hooks
agent-flow install ./agent-harness --register ./movie-web --default-branch main --with-hooks

# 3. Синхронизировать профили/скиллы сервисов и docs/workspace-services.md:
agent-flow install ./agent-harness --sync

# 4. Отвязать сервис:
agent-flow install ./agent-harness --unregister movie-api

# 5. Миграция из single-repo харнесса:
agent-flow install ./agent-harness --migrate-from ./movie-api --dry-run
agent-flow install ./agent-harness --migrate-from ./movie-api --with-hooks

# 6. Multi-repo (при ≤15 репо — eager mount; при >15 репо — авто lazy + compact; чтение/поиск всегда по чистому origin/main):
agent-flow workspace register --from-dir ../services --domain checkout --with-hooks
agent-flow workspace fetch --domain checkout
agent-flow workspace find --domain checkout --kind backend
agent-flow workspace grep "/api/v2/orders/cancel" --count
agent-flow workspace info svc-orders web-checkout --with-deps
agent-flow workspace read svc-orders:api/openapi.yaml
agent-flow workspace ls svc-orders api
agent-flow workspace mount svc-billing --fetch   # опциональное read-only монтирование свежего detached worktree
```

## Локальные файлы в worktree, `dismiss` и диагностика

* **`.worktreeinclude`** в корне репозитория (синтаксис `.gitignore`, включая `!`-отрицания) перечисляет локальные некоммитимые файлы (`.env.local`, `local.properties`, `*.keystore`), которые автоматически копируются в каждый новый worktree без перезаписи существующих. При `FLOW cleanup` нетронутые копии удаляются автоматически, а отредактированные пользователем файлы сохраняются с предупреждением.
* **Отклонение спорных замечаний ревью (`dismiss`):**
  ```bash
  agent-flow flow <slug> dismiss "Вынести helper в отдельный пакет" --reason "оставляем ради простоты"
  agent-flow flow <slug> dismiss          # показать список в JSON
  agent-flow flow <slug> dismiss --clear  # очистить список
  ```
* **Диагностический архив (`dump`):**
  ```bash
  agent-flow dump <slug> [--with-artifacts] [-o ./dir]
  ```
  Собирает `.tar.gz` (`state.json` без `token`, отфильтрованный `metrics.jsonl`, `agent-flow.json`, `git-info.txt`, сохранённые промпты, preview-логи и опционально `docs/features/<slug>/*.md`). Каждый файл прогоняется через `core.Redact` (значения секретных переменных из env и `.env`/`.env.local`, приватные ключи, `Authorization`, пароли в URL и известные префиксы токенов; валидность JSON и git SHA сохраняются).

## Архитектура Go-движка и разработка

```text
cmd/agent-flow/          # CLI-роутер и Composition Root
internal/
├── architecture_test.go # AST-проверка границ слоёв и запрета прямого exec.Command("git")
├── core/               # DI-контейнер (Context), Runtime/Capabilities, HookBus, Plugin, RepoScope, GitRunner, OrcaClient, StateStore, GateConfig, Redact
├── agentrt/            # Адаптеры рантаймов (orca, opencode, codex, claude, manual) и автодетектор Resolve
├── flow/               # Тонкая стейт-машина переходов (только через RepoScope и HookBus)
├── role/               # Выбор моделей/квот/фолбэка, snapshot, 2-фазная сборка промпта и запуск чатов
├── workspace/          # workspace.json, WorkspaceRepoScope, автоопределение фронта, register/sync/unregister/migrate
├── worktree/           # Подготовка worktree, .worktreeinclude и очистка disposable gitignored-кэшей
├── finish/             # Параллельный git merge-tree (finish-plan), merge и cleanup
├── preview/            # Dev-сервер, встроенный HTTP-сервер статики и Orca browser
├── guardrails/         # Чистый bash pre-commit (protected branches + reviewing) и pre-push
├── ask/                # Интерактивные диалоги macOS (osascript с argv)
├── slop/               # Детектор текстового AI-slop
├── dump/               # Сбор диагностических .tar.gz архивов фичи с маскированием секретов (core.Redact)
├── templates/          # //go:embed шаблонов .md/.yaml и previous-workflow.txt
├── installer/          # Установка/обновление по профилям, уборка legacy .py, автокоммит
└── plugins/            # Встроенные DI-плагины (writezones, editguard, secrets, gitpolicy, projectgates, reviewpolicy, fsobservation, previewlifecycle, telemetry, promptcore, frontendui, workspacectx, freshcontext)
```

План дальнейших улучшений — в [ROADMAP.md](ROADMAP.md). Запуск всех тестов с детектором гонок:

```bash
go test -race ./...
```
