# Бенчмарк: Python (`main`) vs Go (`agent-flow`)

- **Платформа:** darwin/arm64 (12 CPUs), go1.26.5
- **Сравнение:** Python `main (8285df7)` vs Go `HEAD (8c4bf26)` (бинарник `10.6 MB`, 0 внешних зависимостей)

## 1. Скорость выполнения (Wall-clock, медиана / p95)

| Сценарий | Python median (p95) | Go median (p95) | Ускорение | Примечание |
|---|---:|---:|---:|---|
| CLI cold start: slop-check (80 lines) | 28.0 ms (29.4 ms) | 6.8 ms (8.6 ms) | **4.12x** | Process startup + regex scan |
| CLI: flow status (flock + git + JSON) | 78.1 ms (82.0 ms) | 21.0 ms (23.7 ms) | **3.72x** | Locked state read |
| Single-repo gates check (15 commits diff + check) | 71.0 ms (73.3 ms) | 39.4 ms (43.4 ms) | **1.80x** | Secrets scan + routine check |
| Multi-repo gates (4 services × 250ms checks + secrets, cold CLI) | 1224.8 ms (1258.1 ms) | 331.1 ms (346.0 ms) | **3.70x** | Both cold CLI: sequential Python vs parallel Go goroutines |
| Multi-repo finish-plan (git merge-tree × 4, cold CLI) | 1084.0 ms (1410.7 ms) | 397.5 ms (475.3 ms) | **2.73x** | Both cold CLI: sequential Python vs parallel Go |
| Git pre-commit guardrail (feature branch commit) | 28.0 ms (233.8 ms) | 38.5 ms (112.4 ms) | **0.73x** | Go adds reviewing-stage check in pure bash |
| Fresh project install (standard, --no-commit) | 829.5 ms (1060.3 ms) | 22.9 ms (24.3 ms) | **36.27x** | Bash+Python copy vs Go //go:embed |

## 2. Эффективность Prompt Cache (две разные фичи: `csv-export` vs `dark-mode`)

| Роль | Python общий префикс | Go общий префикс | Прирост кэшируемого префикса |
|---|---:|---:|---:|
| `planner` | 16 / 33856 B (**0.1%**) | 32912 / 34073 B (**96.6%**) | **+96.5 п.п.** |
| `builder` | 16 / 16341 B (**0.1%**) | 16049 / 16956 B (**94.7%**) | **+94.6 п.п.** |
| `reviewer` | 17 / 18034 B (**0.1%**) | 17329 / 18227 B (**95.1%**) | **+95.0 п.п.** |

## 3. След в целевом репозитории (Footprint & Install)

| Вариант установки | Всего файлов | Из них `.py` | Объём в репо | Время установки (median) |
|---|---:|---:|---:|---:|
| Python (main) | 52 | **10** | 309.0 KB | 829.5 ms |
| Go agent-flow (standard) | 41 | **0** | 109.0 KB | 22.9 ms |
| Go agent-flow (minimal) | 33 | **0** | 83.8 KB | 21.4 ms |

## 4. Пиковое потребление памяти (Peak RSS)

| Команда | Python Peak RSS | Go Peak RSS | Меньше в |
|---|---:|---:|---:|
| `slop-check` | 11.89 MB | 11.81 MB | **1.01x** |
| `flow status` | 21.66 MB | 12.69 MB | **1.71x** |

## 5. Объём контекста и токенов (оценка ~3.5 символа/токен для RU+EN)

### 5.1 Стартовый промпт по ролям (фича #2+: кэшированные vs некэшированные токены)

| Роль | Python всего / uncached | Go всего (cached + uncached) | Снижение uncached-токенов |
|---|---:|---:|---:|
| `planner` | ~6229 tok / **6225 uncached** | ~6235 tok (6003 cached + **232 uncached**) | **26.8x** |
| `builder` | ~3198 tok / **3194 uncached** | ~3306 tok (3127 cached + **179 uncached**) | **17.8x** |
| `reviewer` | ~3579 tok / **3575 uncached** | ~3617 tok (3439 cached + **178 uncached**) | **20.1x** |
| `researcher` | ~2081 tok / **2076 uncached** | ~2118 tok (1967 cached + **151 uncached**) | **13.8x** |

### 5.2 Рост активного окна Builder на 3 раундах правок (`fresh_builder_on_fix: auto`, +5k tok работы/раунд)

| Этап | Python (накопленный чат) | Go (`agent-flow`) | Режим Go | Меньше контекст |
|---|---:|---:|---|---:|
| build (initial) | ~8198 tok | ~8306 tok | reuse | **0.99x** |
| FLOW fix #1 (reuse) | ~13548 tok | ~13656 tok | reuse | **0.99x** |
| FLOW fix #2 (fresh) | ~18898 tok | ~8511 tok | **fresh-context** (handoff) | **2.22x** |
| FLOW fix #3 (fresh) | ~24248 tok | ~8511 tok | **fresh-context** (handoff) | **2.85x** |

**Итог за серию из 5 фич** (Planner + Builder + Reviewer, скидка 90% на prefix cache): Python **~64987** vs Go **~20542** эффективных входных токенов (**экономия 68.4%**). Пиковое окно на 3-м раунде `FLOW fix`: **~24248 → ~8511 токенов** (**2.85x меньше**).
