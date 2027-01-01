# Архитектура YAH

Go 1.24+, только стандартная библиотека. Подробности в [docs/architecture.md](docs/architecture.md).
Границы зависимостей проверяет [internal/architecture_test.go](internal/architecture_test.go).

## Вход и установка

- `cmd/yah` разбирает CLI, собирает контекст и подключает плагины.
- `cmd/yahbench` запускает статические проверки, отчёты и A/B-eval харнесса.
- `cmd/buildversion` вычисляет локальную версию для обоих установщиков.
- `cmd/changelog` валидирует и собирает фрагменты `.changes/unreleased/*.md` в `CHANGELOG.md`.
- `internal/wizard` ведёт интерактивную настройку.
- `internal/installer` устанавливает файлы, формирует пресеты и анализирует миграции.
- `internal/templates` встраивает дерево `files/` и хранит хеши предыдущих шаблонов.
- `internal/updater` проверяет релизы и заменяет бинарник.

## Выполнение задачи

- `internal/core` содержит конфигурацию, граф веток, состояние, интерфейсы и HookBus.
  Он не импортирует другие внутренние пакеты. Git вызывается через `core.GitRunner`.
- `internal/flow` управляет переходами FLOW, согласованием и запуском этапов.
- `internal/role` собирает промпты, запускает роли и проверяет снимки работы.
- `internal/agentrt` реализует адаптеры Orca, CLI и ручного режима.
- `internal/plugins` подключает проверки, политики и контекст через HookBus.
- `internal/worktree` готовит и очищает изолированные рабочие деревья.
- `internal/workspace` ведёт реестр сервисов и их worktree в multi-repo.
- `internal/finish` строит план, проверяет подтверждение, сливает изменения и создаёт PR/MR.
- `internal/guardrails` генерирует и обслуживает Git-хуки.

## Инструменты

- `internal/council` проводит независимый кросс-модельный read-only консилиум.
- `internal/ext` обслуживает внешние коннекторы и секреты.
- `internal/ask` показывает диалоги подтверждения, `internal/preview` управляет превью.
- `internal/slop` проверяет тексты, `internal/usage` считает токены.
- `internal/bench` реализует проверки шаблонов (Слой 1), агрегацию `yah-metrics.jsonl` по `yah_version` и headless A/B-eval (Слой 2).
- `internal/dump` собирает диагностический архив.
- `internal/testutil` изолирует `$HOME` / `~/.yah` и `XDG_*` во временном каталоге для тестовых пакетов.
