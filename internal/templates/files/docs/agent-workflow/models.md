# Модели ролей и резерв

У каждой роли в `DefaultModels` внутри `agent-flow` (`internal/role/models.go`) задан список вариантов `(агент, модель, усилие)` по приоритету (пустое усилие — без уровня усилий).

| Роль | Порядок моделей |
|---|---|
| Researcher | Codex GPT‑6.2 Sol High → Antigravity Gemini Carbon High → Antigravity Claude Opus 5.5 High |
| Planner | Antigravity Gemini Neon Medium → Antigravity Claude Sonnet 5.5 Medium → Codex GPT‑6.2 Sol Medium → OpenCode Go GLM‑5.4 |
| Builder | Codex GPT‑6.2 Sol Medium → Antigravity Gemini Neon Medium → Antigravity Claude Sonnet 5.5 Medium → OpenCode Go GLM‑5.4 |
| Reviewer | OpenCode Go GLM‑5.4 → Antigravity Gemini Neon Medium → Antigravity Claude Sonnet 5.5 Low → Codex GPT‑6.2 Sol Low |

## Выбор перед запуском

Перед созданием чата скрипт читает `orca agent installed` и лимиты из `orca account list` (`rateLimits`). Модели берутся по порядку:

- агент не установлен, провайдер не авторизован или окно лимита заполнено на 100% — модель пропускается;
- лимит от 98% — модель уходит в конец очереди;
- окно, у которого `resetsAt` уже прошёл, не учитывается;
- у Antigravity квоты считаются раздельно: модели Gemini по корзинам `gemini-*`, Claude и GPT по корзинам `3p-*`;
- для провайдеров без данных о лимитах (например, свои прокси в OpenCode) модель считается доступной.

Если `orca agent launch` вернул ошибку и новый чат не появился, скрипт пробует следующую модель. Выбранная модель запоминается по ID сессии в Git-каталоге worktree (`agent-flow-sessions.json`).

## Открытые чаты

Перед отправкой в существующий чат роли скрипт проверяет лимит его модели. При 98% и выше он переименовывает чат в `<Роль> · <slug> (fallback-N)` и создаёт новый чат на следующей доступной модели. Новый чат получает полный стартовый промпт и продолжает по артефактам фичи. Если лимит закончился посреди этапа, Planner выполняет `FLOW fallback`.

Агента и модель любой роли можно сменить вручную в Orca. Сохрани имя чата и worktree, следующее задание придёт в ту же сессию.
