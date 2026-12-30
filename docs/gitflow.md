# GitFlow, тикеты и Git-хуки

Базовые настройки задаются в `yah install`. Для точной настройки добавьте секцию `git` в отслеживаемый файл `.yah.json` проекта.

> Жизненный цикл фичи, `FLOW sync` и `FLOW finish` описаны отдельно в [lifecycle.md](lifecycle.md).

## Выбор схемы

В интерактивном `yah install` включите настройку GitFlow и выберите схему. Для скриптов есть те же четыре пресета. В примерах основная ветка называется `master`. Установщик учитывает реальное имя ветки.

| Команда | Куда попадает задача | Как выпускают изменения |
| --- | --- | --- |
| `yah install --git-flow trunk` | `feature/x → master` | Trunk-based, достаточно `default_branch` |
| `yah install --git-flow release` | `feature/x → release/v0.3.0` | Релиз ответвляют от `master` и сливают обратно |
| `yah install --git-flow gitflow` | `feature/x → develop` | Релиз от `develop` сливают в `master` и `develop` |
| `yah install --git-flow env` | `feature/x → dev` | Изменения продвигают по цепочке `dev → stage → master` |

Явный пресет заменяет старую схему и `branch_template`, сохраняя остальные политики. Перед применением можно добавить `--dry-run`. Без флага неинтерактивная установка не меняет настройки Git. Мастер поддерживает тикеты вида `APP-42` и подставляет `{ticket}-{slug}` в шаблоны задач. Команда `yah migrate` предлагает подходящий пресет по найденным веткам.

## Пример с релизной веткой

```json
{
  "git": {
    "default_branch": "master",
    "branches": {
      "master":  { "tags": "v*" },
      "release": { "branch": "release/v*", "from": "master", "merge_to": ["master"] },
      "feature": { "branch": "feature/{slug}", "into": "release", "default": true },
      "hotfix":  { "branch": "hotfix/{slug}", "into": "master", "backport": ["release"] }
    }
  }
}
```

Ключ задаёт роль, `branch` по умолчанию совпадает с ключом. Ссылки указывают на роли проекта. Запись без `into` описывает точное имя или маску с `*` и `?`. По умолчанию она защищена, для исключения задайте `protected: false`. Поля `from`, `merge_to` и `tags` описывают выпуск. YAH не создаёт релизные ветки и теги автоматически.

У задачи есть `into` и шаблон с обязательным `{slug}` и необязательным `{ticket}`. Задачи по умолчанию не защищены. Для нескольких типов отметьте один как `default: true`. Для единственного типа выбор автоматический. Локальный `branch_pattern` заменяет общий regex. Не совмещайте задачи с `git.branch_template`. Правило роли `push` переопределяет общую политику, при пересечении масок запрет имеет приоритет. Запрет на источнике или цели блокирует публикацию PR/MR.

```bash
yah info git                 # роли, защита и совпадающие ветки
yah info git --json
git branch release/v0.3.0 master   # если этот релиз ещё не начат
echo 'Экспорт CSV' | yah role planner csv --type feature --target release/v0.3.0
yah worktree . urgent --type hotfix
```

При одной подходящей локальной или отслеживаемой удалённой ветке флаг `--target` можно опустить. Если есть несколько релизов, укажите конкретный. При отсутствии совпадений создайте ветку от `from` или смените тип. Явный `--target` задаёт цель синхронизации, слияния и PR. Флаг `--base` задаёт только начальный снимок, а `--branch` меняет имя рабочей ветки. В multi-repo можно повторить флаг для отдельных сервисов, например `--target api=release/v2 --target web=stage`. Собственная схема сервиса заменяет унаследованную.

После слияния релизной ветки (`release/v*`) в `merge_to` и постановки тега релизную ветку нужно удалить локально и на remote (и выполнить `git fetch --prune`). Если `yah info git` помечает ветку как `(уже в ...)` — Оркестратор предупреждает об этом и предлагает создать новую релизную ветку вместо выбора старой.

`FLOW sync`, `finish-plan`, `finish` и `cleanup` используют сохранённую цель. В шаблонах сообщений `{target_branch}` и `{default_branch}` обозначают её же. Локальное слияние выполняется в чистом worktree цели. Если ветка нигде не открыта, YAH обновляет её ссылку только при совпадении SHA с согласованным планом. Основной checkout остаётся на своей ветке. Для PR нужна удалённая база. Результат завершения hotfix включает `backport_hints` с активными ветками для переноса исправления. Сам перенос выполняется отдельно.

## Пример без графа веток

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

Полную схему `.yah.json`, значения по умолчанию и допустимые enum-значения можно вывести командой `yah info config` (или компактно по секции/полю: `yah info config --schema git`, а текущие эффективные значения — `yah info config git.sync_strategy`). Формат `.yah.json` на диске остаётся JSON (выборочное чтение через CLI устраняет избыточный контекст без потери совместимости и без внешних зависимостей).
