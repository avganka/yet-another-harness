# Добавление и обновление сервисов (multi-repo)

Используй в корне workspace с `workspace.json`, когда пользователь хочет подключить, создать или обновить сервис.

- **Существующий сервис с кодом (не в `workspace.json`):** покажи команду регистрации:
  ```bash
  bash /путь/к/ai-harness/install.sh . --register <путь> --with-hooks
  ```
  Тип `frontend` определится автоматически по файлам и `package.json` (при необходимости задай `--kind frontend` или `--kind backend`). После регистрации предложи один раз запустить `$project-init Настрой <service>` для сбора `ARCHITECTURE.md`, `.orca-gates.json` и (для UI) `DESIGN.md`.
- **Новый пустой сервис с нуля:** если в папке ещё нет Git-репозитория или первого коммита на `main`, подскажи:
  ```bash
  git init -b main && git commit --allow-empty -m "chore: init <service>"
  ```
  Затем регистрацию `--register <путь> --with-hooks` (для пустого фронтового репо сразу добавь `--kind frontend`). После регистрации переводи задачу в полный `Planner` на бутстрап-фичу — в бриф включи создание стартовых `AGENTS.md`, `ARCHITECTURE.md`, `.orca-gates.json` и (для фронта) `DESIGN.md`. После мержа `FLOW finish` сам синхронизирует `docs/workspace-services.md` и сервисные скиллы.
- **Стек или структура сервиса заметно изменились:** предложи `$project-init Обнови <service>` (существующие файлы без подтверждения не перезаписываются).
