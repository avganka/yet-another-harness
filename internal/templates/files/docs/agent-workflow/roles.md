# Работа через Planner

В обычном чате на основной ветке (`main`) агент по умолчанию работает как **Оркестратор** ([role-orchestrator.md](role-orchestrator.md)): обсуждает задачу без правок кода и, когда она готова к реализации, через интерактивное окно подтверждения запускает `$planner` (полный или `--quick`) или `$researcher` с переносом итогов обсуждения.

Вызови `$planner` с описанием фичи (для мелкой задачи — с `--quick`). Все дальнейшие сообщения пиши в Planner. Согласование спеки запускает Builder. После проверки результата выбери «Передать на ревью» в форме Planner. Planner запустит Reviewer и до трёх раундов исправлений с повторными проверками. Итог принятой фичи хранится в summary.md. Если в корне есть `ARCHITECTURE.md`, роли читают его первым (шаблон: [ARCHITECTURE-TEMPLATE.md](ARCHITECTURE-TEMPLATE.md)).

[Оркестратор (main)](role-orchestrator.md) · [Инструкции Planner](role-planner.md) · [Модели](models.md) · [Записи](feature.md)

## Отдельное исследование

Вызови `$researcher` с вопросом. [Researcher](role-researcher.md) работает в отдельном worktree. Передать отчёт можно через `$planner Используй исследование csv-memory для фичи csv-export`.

После приёмки Planner предложит отдельно подтвердить план завершения по git.finish_mode (локальное слияние, PR/MR или ручная подготовка). «Позже» сохраняет фичу и её чаты.

## Дополнительные скиллы и гейты

- По требованию: `$migrate` (перенос старого или стороннего харнесса), `$project-init` (разовый сбор `ARCHITECTURE.md`, `.agent-flow.json` и `DESIGN.md`), `$retro` (ретро и улучшение правил после фичи), `$test-cull` (чистка лишних тестов и быстрый gate), `$ui-design` (UI/UX и аудит без AI-slop), `$de-slop` (очистка текстов/UI-копирайта + `agent-flow slop-check`).
- Автоматические гейты (`agent-flow` + плагины): зоны записи, секреты, повторные отказы Reviewer, `fs-observation`, внешние shell-хуки и опциональный `.agent-flow.json` (`routine_checks`). Git-хуки ставятся командой `agent-flow gates install-hooks`.
