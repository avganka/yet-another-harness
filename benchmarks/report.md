# Бенчмарк: Python (`main`) vs Go (`agent-flow`)

- **Платформа:** darwin/arm64 (12 CPUs), go1.26.5
- **Сравнение:** Python `main (8285df7)` vs Go `HEAD (0863eda)` (бинарник `10.7 MB`, 0 внешних зависимостей)

## 1. Скорость выполнения (Wall-clock, медиана / p95)

| Сценарий | Python median (p95) | Go median (p95) | Ускорение | Примечание |
|---|---:|---:|---:|---|
| CLI cold start: slop-check (80 lines) | 30.4 ms (32.9 ms) | 8.2 ms (14.8 ms) | **3.72x** | Process startup + regex scan |
| CLI: flow status (flock + git + JSON) | 84.5 ms (104.1 ms) | 23.3 ms (24.9 ms) | **3.63x** | Locked state read |
| Single-repo gates check (15 commits diff + check) | 75.1 ms (79.6 ms) | 37.3 ms (39.6 ms) | **2.01x** | Secrets scan + routine check |
| Multi-repo gates (4 services × 250ms checks + secrets, cold CLI) | 1342.9 ms (1503.8 ms) | 319.3 ms (328.0 ms) | **4.21x** | Both cold CLI: sequential Python vs parallel Go goroutines |
| Multi-repo finish-plan (git merge-tree × 4, cold CLI) | 1360.1 ms (2199.1 ms) | 481.2 ms (636.8 ms) | **2.83x** | Both cold CLI: sequential Python vs parallel Go |
| Git pre-commit guardrail (feature branch commit) | 38.2 ms (233.6 ms) | 27.2 ms (101.1 ms) | **1.40x** | Go adds reviewing-stage check in pure bash |
| Fresh project install (standard, --no-commit) | 908.9 ms (990.0 ms) | 23.2 ms (28.8 ms) | **39.09x** | Bash+Python copy vs Go //go:embed |

## 2. Эффективность Prompt Cache (две разные фичи: `csv-export` vs `dark-mode`)

| Роль | Python общий префикс | Go общий префикс | Прирост кэшируемого префикса |
|---|---:|---:|---:|
| `planner` | 16 / 33856 B (**0.1%**) | 25716 / 26877 B (**95.7%**) | **+95.6 п.п.** |
| `builder` | 16 / 16341 B (**0.1%**) | 16049 / 16956 B (**94.7%**) | **+94.6 п.п.** |
| `reviewer` | 17 / 18034 B (**0.1%**) | 17329 / 18227 B (**95.1%**) | **+95.0 п.п.** |

## 3. След в целевом репозитории (Footprint & Install)

| Вариант установки | Всего файлов | Из них `.py` | Объём в репо | Время установки (median) |
|---|---:|---:|---:|---:|
| Python (main) | 52 | **10** | 309.0 KB | 908.9 ms |
| Go agent-flow (standard) | 41 | **0** | 101.9 KB | 23.2 ms |
| Go agent-flow (minimal) | 33 | **0** | 76.8 KB | 23.9 ms |

## 4. Пиковое потребление памяти (Peak RSS)

| Команда | Python Peak RSS | Go Peak RSS | Меньше в |
|---|---:|---:|---:|
| `slop-check` | 11.81 MB | 11.67 MB | **1.01x** |
| `flow status` | 21.59 MB | 12.70 MB | **1.70x** |

## 5. Объём контекста и токенов (оценка ~3.5 символа/токен для RU+EN)

### 5.1 Стартовый промпт по ролям (фича #2+: кэшированные vs некэшированные токены)

| Роль | Python всего / uncached | Go всего (cached + uncached) | Снижение uncached-токенов |
|---|---:|---:|---:|
| `planner` | ~6229 tok / **6225 uncached** | ~5015 tok (4784 cached + **231 uncached**) | **26.9x** |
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

**Итог за серию из 5 фич** (Planner + Builder + Reviewer, скидка 90% на prefix cache): Python **~64987** vs Go **~18830** эффективных входных токенов (**экономия 71.0%**). Пиковое окно на 3-м раунде `FLOW fix`: **~24248 → ~8511 токенов** (**2.85x меньше**).
