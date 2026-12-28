# Жизненный цикл фичи (`FLOW`, `sync` и `finish`)

## Оркестратор и роли

- **Оркестратор на `main`** ([AGENTS.md](../internal/templates/files/AGENTS.md), [role-orchestrator.md](../internal/templates/files/docs/agent-workflow/role-orchestrator.md)): при обычном диалоге в основной ветке без указания роли агент читает код и обсуждает архитектуру, не правит файлы в `main` и перед запуском задачи открывает форму выбора режима (`Planner`, `Planner --quick`, `Researcher`, UI-аудит).
- **Researcher** — отдельное исследование кодовой базы и внешних источников без изменения кода.
- **Planner** — формулирует спеку (`spec.md`), координирует Builder и Reviewer, готовит `FLOW finish-plan`.
- **Builder** — реализует задачу в worktree фичи и исправляет замечания ревью (`FLOW fix` на 2–3 раундах открывает чистую сессию с компактным handoff).
- **Reviewer** — проверяет изменения в режиме read-only (на стадии `reviewing` заблокированы коммиты и любые записывающие действия внешних коннекторов).

Подробнее о моделях ролей и квотном фолбэке: [models.md](../internal/templates/files/docs/agent-workflow/models.md).

## Основные шаги одной фичи

1. Запустите `$planner <описание задачи>` (для мелкой задачи — `$planner --quick ...`; для исследования — `$researcher ...`).
2. Согласуйте спеку («Согласовать и запустить»), затем после отчёта Builder передайте работу на ревью (для UI-фич доступно превью через `FLOW preview`).
3. Planner координирует Reviewer и до трёх раундов исправлений (`FLOW fix`).
4. При отставании от основной ветки выполняется `FLOW sync`.
5. После приёмки Planner показывает `FLOW finish-plan` и по подтверждению запускает `FLOW finish`.

## Как работает `FLOW sync`

Допустим, от общей базы `B` разработчик сделал `F1` и `F2`, а в основной ветке (например, `develop`) появился `D`. После подтверждения `FLOW` фиксирует SHA базы `D` и передаёт Builder команду для каждого затронутого репозитория.

| `sync_strategy` | Действие Builder | Результат |
|---|---|---|
| `merge` (по умолчанию) | `git merge D` | `F2` и `D` должны быть предками результата. После проверок возвращается `accepted`. |
| `rebase` | `git rebase D` | Получается `D → F1′ → F2′`. `FLOW` проверяет линейность и наличие `D`, сбрасывает прежнее одобрение и возвращает `ready`. Перед завершением нужен `FLOW approve НОВЫЙ_SHA` и новое ревью. |

Исходный SHA в `analysis.md` и `implementation.md` сохраняется. Новый диапазон ревью берётся из состояния `FLOW`. Если ветка опубликована, после rebase обычный push может быть отклонён. `FLOW` не выполняет force push.

## Что делает `FLOW finish`

Сначала покажите пользователю `FLOW finish-plan`. Только после подтверждения выполните `FLOW finish FINGERPRINT`. Изменение плана требует нового согласия.

- `local-merge` (по умолчанию) — сливает локально в `default_branch` (по умолчанию `main`) без push. `merge_strategy` принимает `no-ff`, `ff-only` или `squash`. После squash очистка сохраняет локальную ветку.
- `manual` — выводит команды `git push` для пользователя и оставляет worktree в состоянии `prepared`.
- `pr` — публикует проверенный SHA через Git и находит или создаёт PR/MR через коннектор из `git.pr.connector`. Коннектор берёт заголовок из первой строки `summary.md`, а описание — из всего файла. Нужны разрешённый push, актуальная remote-tracking ветка и настроенный токен коннектора. Ссылки доступны в `pr_urls`, стадия — `pr_open`. Worktree сохраняется. Явный `FLOW cleanup SOURCE` требует чистого дерева и сохраняет локальные ветки. Подробнее: [Настройка публикации](connectors.md#публикация-через-flow-finish).

Через коннектор публикации поддерживаются `draft`, `labels`, `reviewers`, `auto_merge`, `squash` и `delete_branch` (для GitHub удаление ветки при `auto_merge` задаётся в настройках репозитория). Для self-hosted серверов SSH remote сопоставляется по имени хоста, даже если HTTPS API работает на нестандартном порту.

## Завершение в multi-repo

В multi-repo стратегия `sync` и режим завершения (`finish_mode`) задаются общими на уровне workspace. PR/MR открываются только для изменённых репозиториев. При `commit_artifacts: "local-only"` записи `docs/features` коммитятся в ветку корневого репозитория workspace и не копируются в сервисы (в single-repo этот режим коммитит записи только для локального слияния). Другие значения `commit_artifacts` — `always` и `never`. Незакоммиченные записи блокируют `FLOW cleanup` до сохранения.

## Локальные файлы (`.worktreeinclude`), `FLOW dismiss` и `dump`

- **`.worktreeinclude`** в корне репозитория (синтаксис `.gitignore`, включая `!`-отрицания) перечисляет локальные некоммитимые файлы (`.env.local`, `local.properties`, `*.keystore`), которые автоматически копируются в каждый новый worktree без перезаписи существующих. При `FLOW cleanup` нетронутые копии удаляются, а изменённые пользователем файлы сохраняются с предупреждением.
- **Реестр `dismissed` замечаний (`FLOW dismiss`):** спорное замечание ревью можно пометить как принятое к сведению — оно исключается из `RepeatedRejection` и передаётся в `PromptDynamic` для Reviewer (не поднимать повторно) и Builder на `fixing` (не исправлять):
  ```bash
  agent-flow flow <slug> dismiss "Вынести helper в отдельный пакет" --reason "оставляем ради простоты"
  agent-flow flow <slug> dismiss          # показать список в JSON
  agent-flow flow <slug> dismiss --clear  # очистить список
  ```
- **Диагностический архив (`agent-flow dump`):** собирает `.tar.gz` (`state.json` без `token`, отфильтрованный `metrics.jsonl`, `agent-flow.json`, `git-info.txt`, промпты, preview-логи и с `--with-artifacts` файлы `docs/features/<slug>/*.md`) с маскированием секретов через `core.Redact`:
  ```bash
  agent-flow dump <slug> [--with-artifacts] [-o ./dir]
  ```

Настройка веток, тикетов и Git-хуков описана в [gitflow.md](gitflow.md).
