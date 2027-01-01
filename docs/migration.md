# Миграция старого или собственного харнесса (`yah migrate`)

В терминале проекта с установленным бинарником запустите одну команду. Её можно использовать ещё до установки шаблонов:

```bash
yah migrate
```

В Orca откроется чат «Миграция · имя проекта». В Codex, Claude Code и OpenCode разговор продолжится в терминале. Первое сообщение уже отправлено. Помощник сам изучит правила и предложит план. Дальше отвечайте в том же чате.

Пример диалога для проекта с проверкой API:

> **Помощник** — Нашёл правила Cursor и проверку совместимости API перед ревью. Предлагаю перенести правила в AGENTS.md, а проверку подключить к сдаче работы Builder. Оставить её обязательной для всех изменений?
>
> **Ты** — Только для изменений в api/. И сохрани текущие Git-хуки.
>
> **Помощник** — Сохраню Git-хуки. Добавлю проверку для api/ и протестирую её на совместимом и несовместимом изменениях. Применить план?
>
> **Ты** — Да.

После согласования помощник сам применит план, адаптирует скиллы, напишет нужные проектные хуки и покажет результаты проверок. Если шаблоны уже установлены и вы в чате агента, достаточно написать [`$migrate`](../internal/templates/files/.agents/skills/migrate/SKILL.md) прямо там.

## Параметры и автоматизация

- С `--runtime` можно выбрать рантайм. В `manual` CLI покажет готовое сообщение для чата. Вне интерактивного терминала без явного `--runtime` команда выводит JSON-план. Для скриптов используйте `--plan`, он всегда работает локально без запуска агента. Флаг `--prompt` печатает служебную инструкцию для агента.
- По умолчанию источник и цель совпадают. С `--from` укажите каталог исходного проекта. В `review` перечислены найденные файлы для разбора, включая инструкции, документацию и ADR (`docs/`, `adr/`, `decisions/`), скиллы, хуки, скрипты и CI. В `missing_setup` отмечено, чего не хватает для полного перехода на FLOW (`agents_entrypoint`, `ARCHITECTURE.md`, `DESIGN.md`, `routine_checks`, `runtime`, `role_models`, `git_policy`, `git_hooks`, `workspace.json`), в `legacy_configs` — устаревшие файлы (`.orca-gates.json` и др.), а в `warnings` — потенциальные конфликты (например, дублирование `default_branch` в `workspace.json` при multi-repo). Содержимое команд в отчёт не попадает — до применения проверьте их в исходном файле.
- CLI ищет по порядку `.orca-gates.json`, `docs/agent-workflow/gates.json`, `.orca-flow.json`, `.agent-flow.json`, `.yah.json`, `docs/agent-workflow/config.json`. Из первого найденного переносит все совместимые поля (`config_version`, `embedded_docs`, `packs`, `routine_checks`, `timeout_seconds`, `preview_command`, `preview_url`, `preview_ready_timeout`, `fresh_builder_on_fix`, `fs_observation`, `runtime`, `runtime_models`, `role_models`, `council`, `git`) в `add_fields`, оставляя `hooks` в `manual_fields` для явной проверки. При `"embedded_docs": true` шаблоны `docs/agent-workflow/*` и `.agents/skills/*` не записываются на диск (инструкции читаются через `yah doc <name>`). Актуальная версия схемы конфигурации (`config_version`: `1`) автоматически проставляется при `yah install` / `yah sync` и `yah migrate`.
- Дополнительно `--plan` выполняет локальный статический автодетект (`detected` и `auto_fields`, без запуска внешних команд и утечки секретов): определяет `packs` (включая монорепо-подпапки), `routine_checks` и `timeout_seconds`, `preview_*` для фронтенда, активный `runtime` (встроенных дефолтных моделей в `yah` нет — при отсутствии `role_models` в `orca` попадает в `missing_setup` и `agent_analyze` для живого выбора через `yah info models --runtime orca`), `fresh_builder_on_fix`, `fs_observation`, политику `git` (`default_branch`, `protected_branches`, `remote`, `fetch_before_branch`, `recommended_preset` в отчёте `detected.git` для выбора `git.branches` через интерактивный `yah install` / `yah sync` или `yah info git` — в `.yah.json` не записывается, `branch_template`, `ticket_pattern`, `commit_preset`, `commit_example`, `sync_strategy`, `merge_strategy`, `finish_mode`, `push_policy`, `commit_artifacts`, `pr.provider`/`pr.connector`), устаревшие хуки `# orca-git-guardrail`, устаревшие CLI-вызовы `v0.1–0.2` (`detected.legacy_cli`), legacy-идентификаторы в `.yah.json` (`normalized_fields`: `council.members[].cli`, `"agy"`, суффиксы reasoning у `antigravity`, `#variant` у `opencode` — при `--apply` нормализуются in-place), кандидатов в `hooks`, локальные файлы для `.worktreeinclude` и сводку сервисов `detected.services` в multi-repo. Всё, что нельзя определить статически (выбор агентов/моделей ролей, настройка `council` из установленных агентов `claude`/`codex`/`antigravity` (CLI `agy`)/`opencode`, подключение `critical-thinking.md` + `$council` в `AGENTS.md`, проектная память `.yah/slop.json` через `yah gates slop rules|learn`, формат коммитов из истории git, правила релизов, PR-настройки, кастомные хуки, `domain`/`summary`/`depends_on` в `workspace.json`), попадает в чек-лист `agent_analyze` для глубокого разбора агентом. При `--apply` отсутствующие поля из `add_fields` и `auto_fields` добавляются в `.yah.json` (включая дозаполнение отсутствующих ключей внутри существующего объекта `git`, без добавления `branch_template` поверх существующей схемы `git.branches`) без перезаписи уже заданных значений. Полную схему и допустимые enum-значения можно посмотреть через `yah info config`.

### Замена устаревших CLI `v0.1–0.2`

| Устаревшая команда | Актуальная команда в `v0.3.0` |
| --- | --- |
| `yah setup` | `yah install` |
| `yah runtime` / `yah models` / `yah config` | `yah info runtime` / `yah info models` / `yah info config` / `yah info git` |
| `yah secrets` | `yah ext secrets` |
| `yah slop-check` | `yah gates slop` |
| `--profile ...` | Удалён в `v0.3.0` (используй `role_models` / `runtime_models` или `yah info models`) |
- Единым источником правды для `default_branch` всегда является `.yah.json` (`git.default_branch`) — и в single-repo, и в multi-repo (сервис наследует значение корня и при отличии переопределяет его в `<service>/.yah.json`, а `default_branch` в `workspace.json` используется лишь как legacy-фолбэк). Устаревшие git-хуки `# orca-git-guardrail` обновляются автоматически командой `yah gates install-hooks` с сохранением пользовательских хуков.
- Для применения повторите команду с теми же путями и флагами, заменив `--plan` на `--apply` со значением `fingerprint`. CLI пересчитает план. Конфликты шаблонов или изменение запланированных операций остановят запись. Как при установке, существующий `AGENTS.md` сохраняется.
- Для кастомного multi-repo контейнера без `workspace.json` укажите `--workspace` (добавляет multi-repo гайд и помогает инициализировать `workspace.json` + зарегистрировать сервисы). Отдельные сервисы мигрируются через `--config-only` (автозаполнение сервисных `packs`, `routine_checks`, `timeout_seconds`, `preview_*`). У команды `workspace migrate` другая задача — подключить single-repo к уже созданному workspace.
