---
name: researcher
description: "Открыть исследование или обсуждение с проверкой кода и первоисточников в Orca без запуска фичи."
---

# Researcher

Выбери короткий английский slug из вопроса или возьми указанный пользователем. Для продолжения сохрани slug. Сохрани в запросе ограничения пользователя на источники и доступ к сети.

- **Обсудить / решить без отдельного worktree (быстро, по умолчанию для вопросов):** добавь `--no-worktree`.
- **Изолированный worktree (`research/<slug>`):** запусти без `--no-worktree` (добавляй `--base` только по явной просьбе).
- **Удалить ненужный worktree исследования:** `agent-flow role researcher SLUG --cleanup`.

```bash
agent-flow role researcher SLUG --no-worktree <<'AGENT_FLOW_RESEARCH_END'
Вопрос пользователя
AGENT_FLOW_RESEARCH_END
```

Сообщи имя чата и slug. Не запускай Planner автоматически. Для продолжения пиши в Researcher. При ошибке не повторяй отправку вслепую.
