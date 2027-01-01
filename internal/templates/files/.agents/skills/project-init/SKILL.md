---
name: project-init
description: "Разовый онбординг проекта после yah install: собрать компактный ARCHITECTURE.md, быстрый .yah.json и (для UI) DESIGN.md."
---

# Project Init (Разовый профиль проекта)

Запускай один раз после `yah install` в новом или существующем репозитории. Production-код не меняй.

## Шаги

1. **Проверь режим (`single-repo` или `multi-repo`):** если в корне есть `workspace.json`, работай в multi-repo режиме ниже; иначе действуй в текущем репозитории.
2. **Изучи стек и команды проверок:** посмотри конфиги сборки (`package.json`, `pyproject.toml`, `Makefile`, `Cargo.toml`, `go.mod` и т.п.), структуру папок и существующие тесты.
3. **Создай `ARCHITECTURE.md` (строго ≤60 строк):** используй шаблон `docs/agent-workflow/ARCHITECTURE-TEMPLATE.md`. Укажи реальный стек, карту ключевых папок, инварианты и раздели проверки на **быстрый routine gate (секунды)** и **полный suite**. Для backend-проектов кратко зафиксируй в `ARCHITECTURE.md` конвенции API и БД: формат ошибок, политику IDOR (`404` по умолчанию или `403` по контракту) и модель миграций (`forward-only` или обратимые `up`/`down`).
4. **Настрой `.yah.json`:** подбери 1–2 быстрые детерминированные команды для `routine_checks` (typecheck / lint / быстрые unit-тесты) и **проверь их запуском** в терминале, чтобы убедиться, что они проходят за секунды. Если проект переопределяет встроенный доменный пак локальным файлом `docs/agent-workflow/packs/<name>.md`, учти, что локальный файл **целиком заменяет** встроенный пак (автоматического мержа нет).
5. **Если в проекте есть UI/фронтенд:** зафиксируй текущую визуальную систему (токены, палитру, шрифты, сетку, компоненты) в `DESIGN.md`, разделяя базовую палитру и семантические токены (`Surface`/`Text`/`Border`/`Action` для Light/Dark). Если у проекта нестандартная команда локального запуска превью (отличная от `scripts.dev`/`start`/`preview` в `package.json`), добавь в `.yah.json` опциональные поля `preview_command` (поддерживает `{port}`) и `preview_url` для `FLOW preview`. Для чистого бэкенда/CLI пропусти этот шаг.
6. **Проверь `AGENTS.md`:** если в нём нет упоминания `ARCHITECTURE.md`, предложи добавить одну строку (`Если в корне проекта есть ARCHITECTURE.md, прочитай его перед разведкой репозитория.`).

## Multi-repo режим (`workspace.json`)

Если в корне есть `workspace.json`, разделяй системный и сервисный уровни:
1. **В корне workspace (`agent-harness/`):** создай системный `ARCHITECTURE.md` (≤60 строк) — только список сервисов, их роли, сетевые/API-контракты, общие инварианты и схему деплоя. Не дублируй внутренности сервисов.
2. **Внутри каждого зарегистрированного сервиса** (или одного указанного пользователем, например `$project-init Настрой movie-api`):
   - путь бери из `workspace.json` (через `yah workspace list`);
   - если сервис ещё пуст (нет кода/тестов), пропусти `.yah.json` и сообщи, что его можно настроить позже;
   - иначе создай внутри самого сервиса его локальные `ARCHITECTURE.md` (≤60 строк), `.yah.json` (проверив `routine_checks` запуском в папке сервиса) и `DESIGN.md` (только для UI-сервисов). Файлы ядра харнесса (`.agents/skills/` ядра и `docs/agent-workflow/`) в сервисы НЕ копируй.
3. **Синхронизация индекса:** после создания или обновления файлов сервисов запусти `yah workspace sync`, чтобы обновить `docs/workspace-services.md`.

## Правила безопасности

- Если `ARCHITECTURE.md`, `.yah.json` или `DESIGN.md` уже существуют — сначала покажи diff/предложение и не перезаписывай без подтверждения.
- В конце выведи краткий список созданных файлов и результат прогона `routine_checks`.

## GitFlow

При настройке GitFlow согласуй секцию `git` в `.yah.json` (актуальную схему и enum-значения можно проверить через `yah info config --schema [ключ...]`, например `yah info config --schema git`): `default_branch` (**единый источник правды в `.yah.json` для single-repo и multi-repo; сервис наследует `git.default_branch` из корневого `.yah.json` и переопределяет в своём `.yah.json` только при отличии**), `protected_branches`, `remote`, `fetch_before_branch`, `branch_template`, `ticket_pattern`, требования к коммитам (`commit_preset`: `"conventional"` или `commit_pattern`), `push_policy` (`"deny"` по умолчанию | `"feature-only"` | `"allow"`), `sync_strategy` (`"merge"` по умолчанию | `"rebase"`), `finish_mode` (`"local-merge"` по умолчанию | `"pr"` | `"manual"`), `merge_strategy` (`"no-ff"` по умолчанию | `"ff-only"` | `"squash"`), `commit_artifacts` (`"local-only"` по умолчанию | `"always"` | `"never"`). Для `pr` настрой `connector`/`provider` (`"auto"` по умолчанию | `"github"` | `"gitlab"`), `squash`, `delete_branch` и `auto_merge`. После изменения политик обнови хуки через `yah gates install-hooks`.
