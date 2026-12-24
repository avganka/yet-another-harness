# Работа через Planner

Вызови `$planner` с описанием фичи (для мелкой задачи — с `--quick`). Все дальнейшие сообщения пиши в Planner. Согласование спеки запускает Builder. После проверки результата выбери «Передать на ревью» в форме Planner. Planner запустит Reviewer и до трёх раундов исправлений с повторными проверками. Итог принятой фичи хранится в summary.md. Если в корне есть `ARCHITECTURE.md`, роли читают его первым (шаблон: [ARCHITECTURE-TEMPLATE.md](ARCHITECTURE-TEMPLATE.md)).

[Инструкции Planner](role-planner.md) · [Модели](models.md) · [Записи](feature.md)

## Отдельное исследование

Вызови `$researcher` с вопросом. [Researcher](role-researcher.md) работает в отдельном worktree. Передать отчёт можно через `$planner Используй исследование csv-memory для фичи csv-export`.

После приёмки Planner предложит отдельно подтвердить локальное слияние в main и удаление worktree. «Позже» сохраняет фичу и её чаты.

## Дополнительные скиллы и гейты

- По требованию: `$project-init` (разовый сбор `ARCHITECTURE.md`, `.orca-gates.json` и `DESIGN.md`), `$retro` (ретро и улучшение правил после фичи), `$test-cull` (чистка лишних тестов и быстрый gate), `$ui-design` (UI/UX и аудит без AI-slop), `$de-slop` (очистка текстов/UI-копирайта + `slop_check.py`).
- Автоматические гейты (`gates.py`): зоны записи, секреты, повторные отказы Reviewer и опциональный `.orca-gates.json` (`routine_checks`). Git-хуки ставятся командой `python3 -B docs/agent-workflow/gates.py install-hooks`.
