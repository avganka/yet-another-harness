# GitFlow, тикеты и Git-хуки

Базовые настройки задаются в `yah setup`. Для точной настройки добавьте секцию `git` в отслеживаемый файл `.yah.json` проекта.

> Жизненный цикл фичи, `FLOW sync` и `FLOW finish` описаны отдельно в [lifecycle.md](lifecycle.md).

## Пример конфигурации `.yah.json`

Пример для команды с веткой `develop` и задачами вида `APP-42`:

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
      "connector": "gitlab",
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
yah gates install-hooks
echo 'Добавить экспорт CSV' | yah role planner csv-export --ticket APP-42
# Или только создать worktree
yah worktree . csv-export --ticket APP-42
```

## Ветки, тикеты и коммиты

- Обе команды выше используют `feature/APP-42-csv-export`. Явные `--branch` и `--base` имеют приоритет.
- По умолчанию перед созданием новой ветки выполняется `fetch`, если настроен `remote`. При отставании локальной ветки используется полученный SHA, основной checkout остаётся без изменений. Ошибка `fetch` останавливает запуск. Для автономной работы задайте `fetch_before_branch: false`. Перед локальным завершением актуализируйте основной checkout, если он ещё не содержит базу фичи.
- ID тикета сохраняется в состоянии фичи. Без флага `--ticket` Planner может взять его из поля `- Тикет — APP-42` в `spec.md` или из имени ветки по `ticket_pattern`. Для создания ветки с ID передавайте его сразу.
- `FLOW done` и `yah gates check BASE [END]` проверяют заголовки всех коммитов диапазона, кроме merge-коммитов. Свой regex `commit_pattern` имеет приоритет над `commit_preset`. В обоих regex можно использовать `{ticket}`. Нативный `commit-msg` не устанавливается.

## Git-хуки и защита веток

После изменения правил переустановите хуки (`yah gates install-hooks`):

- `pre-commit` защищает `main`, `master`, основную ветку и дополнительные шаблоны с `*` и `?`, а также блокирует коммиты во время активного этапа `reviewing`.
- `pre-push` поддерживает `deny` (по умолчанию), `feature-only` (только незащищённые ветки) и `allow` (без ограничений push).
- Для ручного исключения: `YAH_ALLOW_MAIN_COMMIT=1`, `YAH_ALLOW_REVIEW_COMMIT=1`, `YAH_ALLOW_PUSH=1`.
- Пользовательские хуки сохраняются. Локальные хуки можно обойти, поэтому обязательные ограничения закрепляйте также на сервере.

## Наследование в multi-repo

**Единым источником правды для `default_branch` и остальных правил GitFlow всегда является `.yah.json` (`git.default_branch`)** — и в single-repo, и в multi-repo. В multi-repo сервис наследует `git.default_branch` и общую секцию `git` из корневого `.yah.json` и может переопределить `default_branch`, шаблон ветки, проверки, `remote` и параметры PR в своём `<service>/.yah.json`. Поле `default_branch` в `workspace.json` (если осталось со старых версий) используется только как фолбэк при отсутствии `git.default_branch` в `.yah.json`; приоритет: `workspace.local.json` → `<service>/.yah.json` → `workspace.json` (сервис) → корневой `.yah.json` → `workspace.json` (корень) → `"main"`. Стратегия `sync` и режим завершения (`finish_mode`) остаются общими — см. [lifecycle.md](lifecycle.md).

Полную схему `.yah.json`, значения по умолчанию и допустимые enum-значения можно вывести командой `yah config schema`.
