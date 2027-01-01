# Жизненный цикл фичи (`FLOW`, `sync` и `finish`)

## Оркестратор, роли и доменные паки

- **Оркестратор на `main`** ([AGENTS.md](../internal/templates/files/AGENTS.md), [role-orchestrator.md](../internal/templates/files/docs/agent-workflow/role-orchestrator.md)): при обычном диалоге в основной ветке без указания роли агент ведёт быстрые обсуждения и навигацию по коду без правок в `main`, определяет подходящие доменные паки (`--pack`) и через одно окно подтверждения запускает `Planner` (`--quick` или полный) либо `Researcher`.
- **Researcher** — глубокое изолированное исследование (веб-поиск по первоисточникам, сравнение технологий, тяжёлое расследование, spike) в чистом контексте с обязательным отчётом `docs/research/<slug>.md` (который затем можно передать в `Planner` через `--research <slug>`).
- **Planner** — формулирует спеку (`spec.md`), координирует Builder и Reviewer, готовит `FLOW finish-plan`.
- **Builder** — реализует задачу в worktree фичи и исправляет замечания ревью (`FLOW fix` на 2–3 раундах открывает чистую сессию с компактным handoff).
- **Reviewer** — проверяет изменения в режиме read-only (на стадии `reviewing` заблокированы коммиты и любые записывающие действия внешних коннекторов).

### Доменные паки (`--pack` / `.yah.json` → `"packs"`)

Поверх четырёх процессных ролей `yah` поддерживает подключаемые доменные паки: **`backend`**, **`frontend`**, **`ios`**, **`android`**, **`devops`** (и любые кастомные паки проекта в `docs/agent-workflow/packs/<name>.md`):

- Встроенные 5 паков вшиты в `//go:embed` внутри бинарника `yah` и не копируются в целевые репозитории при `yah install`/`yah sync`.
- Каждая роль получает **только свою компактную секцию** (`## Planner` / `## Builder` / `## Reviewer` / `## Researcher`) в кэшируемом `PromptStatic` (Prefix Prompt Cache сохранён).
- **Порядок выбора:** явный `--pack` (сохраняется в `FlowState` фичи и объединяется с паками затронутых сервисов на `FLOW build` в multi-repo) → `"packs"` в `.yah.json` → автодетекция по маркерам репозитория.
- **Базовый режим без паков (`packs: []`):** для CLI-утилит, библиотек и скриптов автодетекция возвращает пустой список (или можно явно задать `"packs": []` в `.yah.json`) — работают чистые базовые роли без лишнего контекста.

Подробнее о моделях ролей и квотном фолбэке: [models.md](../internal/templates/files/docs/agent-workflow/models.md).

## Основные шаги одной фичи

1. Запустите `$planner <описание задачи>` (для мелкой задачи — `$planner --quick ...`; для исследования — `$researcher ...`).
2. Согласуйте спеку («Согласовать и запустить»), затем после отчёта Builder передайте работу на ревью (для UI-фич доступно превью через `FLOW preview`).
3. Planner координирует Reviewer и до трёх раундов исправлений (`FLOW fix`).
4. При отставании от основной ветки выполняется `FLOW sync`.
5. После приёмки Planner показывает `FLOW finish-plan` и по подтверждению запускает `FLOW finish`.

## Delivery Autopilot (`FLOW build --auto`)

После однократного согласования `spec.md` (`FLOW build [DRAFT] --auto [--until accepted|draft-pr|finish] [--max-wall-time 30m] [--step-timeout 15m] [--max-steps 8]`) движок автономно прогоняет цикл `build → ready → approve → review ↔ fix → recheck → accepted` (и опционально `draft-pr` / `finish`):

- **Orca:** переходы `ready → approve`, `changes → fix`, `fixed → recheck` запускаются асинхронно из `FLOW done` без пробуждения `Planner`; `Planner` просыпается только на `accepted` или при срабатывании Circuit Breaker / паузы.
- **Headless CLI (`opencode`, `codex`, `claude`):** внешний `yah flow <slug> build --auto` держит `yah-<slug>.run.lock` (конфликт → код `4`) и ведёт плоский цикл с `step_timeout` и `idle_timeout` (`5m`) с убийством группы процессов (код `5`). При `stop_at: "draft-pr"` / `"finish"` детерминированно собирает `summary.md` и выполняет `finish-plan` → `finish` без авто-`cleanup`.
- **Управление и защита:** `FLOW auto off` останавливает дальнейший автоцикл без убийства текущего этапа; `FLOW resume` обновляет бюджет и продолжает работу (в CLI при свободном `run.lock` перезапускает прерванный активный этап в свежей сессии). Встроены Circuit Breakers (`max_wall_time`, `max_steps`, `EditGuard` manual edits, `max_diff_files`, `escalate_paths`, `RepeatedRejection`, `Fixes >= 3`, изменение `.yah.json`, запрет `FLOW dismiss`) и детерминированный Diff Integrity Check. Настройки задаются в секции `"auto"` в `.yah.json` (`stop_at`, `max_wall_time`, `step_timeout`, `max_diff_files`, `escalate_paths`).

## Как работает `FLOW sync`

Допустим, от общей базы `B` разработчик сделал `F1` и `F2`, а в основной ветке (например, `develop`) появился `D`. После подтверждения `FLOW` фиксирует SHA базы `D` и передаёт Builder команду для каждого затронутого репозитория.

| `sync_strategy` | Действие Builder | Результат |
|---|---|---|
| `merge` (по умолчанию) | `git merge D` | `F2` и `D` должны быть предками результата. После проверок возвращается `accepted`. |
| `rebase` | `git rebase D` | Получается `D → F1′ → F2′`. `FLOW` проверяет линейность и наличие `D`, сбрасывает прежнее одобрение и возвращает `ready`. Перед завершением нужен `FLOW approve НОВЫЙ_SHA` и новое ревью. |

Исходный SHA в `analysis.md` и `implementation.md` сохраняется. Новый диапазон ревью берётся из состояния `FLOW`. Если ветка опубликована, после rebase обычный push может быть отклонён. `FLOW` не выполняет force push.

## Что делает `FLOW finish`

Сначала покажите пользователю `FLOW finish-plan`. Только после подтверждения выполните `FLOW finish FINGERPRINT`. Изменение плана требует нового согласия.

- `local-merge` (по умолчанию) — сливает локально в сохранённую `target_branch` (для старых задач в `default_branch`) без push. `merge_strategy` принимает `no-ff`, `ff-only` или `squash`. После squash очистка сохраняет локальную ветку.
- `manual` — выводит команды `git push` для пользователя и оставляет worktree в состоянии `prepared`.
- `pr` — публикует проверенный SHA через Git и находит или создаёт PR/MR через коннектор из `git.pr.connector`. Коннектор берёт заголовок из первой строки `summary.md`, а описание — из всего файла. Нужны разрешённый push, актуальная remote-tracking ветка и настроенный токен коннектора. Ссылки доступны в `pr_urls`, стадия — `pr_open`. Worktree сохраняется. Явный `FLOW cleanup SOURCE` требует чистого дерева и сохраняет локальные ветки. Подробнее: [Настройка публикации](connectors.md#публикация-через-flow-finish).

Через коннектор публикации поддерживаются `draft`, `labels`, `reviewers`, `auto_merge`, `squash` и `delete_branch` (для GitHub удаление ветки при `auto_merge` задаётся в настройках репозитория). Для self-hosted серверов SSH remote сопоставляется по имени хоста, даже если HTTPS API работает на нестандартном порту.

## Завершение в multi-repo

В multi-repo стратегия `sync` и режим завершения (`finish_mode`) задаются общими на уровне workspace. PR/MR открываются только для изменённых репозиториев. При `commit_artifacts: "local-only"` записи `docs/features` коммитятся в ветку корневого репозитория workspace и не копируются в сервисы (в single-repo этот режим коммитит записи только для локального слияния). Другие значения `commit_artifacts` — `always` и `never`. Незакоммиченные записи блокируют `FLOW cleanup` до сохранения.

## Локальные файлы (`.worktreeinclude`), `FLOW dismiss` и `dump`

- **`.worktreeinclude`** в корне репозитория (синтаксис `.gitignore`, включая `!`-отрицания) перечисляет локальные некоммитимые файлы (`.env.local`, `local.properties`, `*.keystore`), которые автоматически копируются в каждый новый worktree без перезаписи существующих. При `FLOW cleanup` нетронутые копии удаляются, а изменённые пользователем файлы сохраняются с предупреждением.
- **Реестр `dismissed` замечаний (`FLOW dismiss`):** спорное замечание ревью можно пометить как принятое к сведению — оно исключается из `RepeatedRejection` и передаётся в `PromptDynamic` для Reviewer (не поднимать повторно) и Builder на `fixing` (не исправлять):
  ```bash
  yah flow <slug> dismiss "Вынести helper в отдельный пакет" --reason "оставляем ради простоты"
  yah flow <slug> dismiss          # показать список в JSON
  yah flow <slug> dismiss --clear  # очистить список
  ```
- **Диагностический архив (`yah dump`):** собирает `.tar.gz` (`state.json` без `token`, отфильтрованный `metrics.jsonl`, `yah.json`, `git-info.txt`, промпты, preview-логи и с `--with-artifacts` файлы `docs/features/<slug>/*.md`) с маскированием секретов через `core.Redact`:
  ```bash
  yah dump <slug> [--with-artifacts] [-o ./dir]
  ```
- **Пост-компакшн реориентация (`yah flow [<slug>] status --reorient`):** выводит компактный (≤20 строк) якорь состояния — приоритет файлов/команд над summary компакшна, стадию `FLOW`, текущую ветку и `HEAD`, `next_guidance`, пути `docs/features/<slug>/*.md`, усечённый `git status --short` и последние 3 коммита. Без `<slug>` команда `yah flow status --reorient` автодетектит активную фичу (при >1 матчит текущую ветку) и тихо завершается с кодом `0` при отсутствии активной фичи. Для Claude Code хук `SessionStart` (`"matcher": "compact"`) подключается опционально через `yah install --with-claude-hook` или пункт меню `2. Настроить опции` мастера `yah install`.

Настройка веток, тикетов и Git-хуков описана в [gitflow.md](gitflow.md).
