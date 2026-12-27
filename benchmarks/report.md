# Бенчмарк: Python (`main`) vs Go (`orca-flow`)

- **Платформа:** darwin/arm64 (12 CPUs), go1.26.5
- **Сравнение:** Python `main (8285df7)` vs Go `HEAD (fda1f04)` (бинарник `10.4 MB`, 0 внешних зависимостей)

## 1. Скорость выполнения (Wall-clock, медиана / p95)

| Сценарий | Python median (p95) | Go median (p95) | Ускорение | Примечание |
|---|---:|---:|---:|---|
| CLI cold start: slop-check (80 lines) | 27.8 ms (29.2 ms) | 7.5 ms (16.0 ms) | **3.72x** | Process startup + regex scan |
| CLI: flow status (flock + git + JSON) | 74.1 ms (76.2 ms) | 19.8 ms (20.2 ms) | **3.74x** | Locked state read |
| Single-repo gates check (15 commits diff + check) | 77.8 ms (82.4 ms) | 43.1 ms (51.9 ms) | **1.81x** | Secrets scan + routine check |
| Multi-repo gates (4 services × 250ms checks + secrets) | 1219.5 ms (1276.5 ms) | 319.9 ms (320.6 ms) | **3.81x** | Sequential Python vs Parallel Go goroutines |
| Multi-repo finish-plan (git merge-tree × 4 services) | 1200.5 ms (1436.6 ms) | 464.8 ms (473.7 ms) | **2.58x** | Sequential vs Parallel merge-tree |
| Git pre-commit guardrail (feature branch commit) | 23.7 ms (227.2 ms) | 33.2 ms (104.3 ms) | **0.71x** | Go adds reviewing-stage check in pure bash |
| Fresh project install (standard, --no-commit) | 739.6 ms (833.8 ms) | 21.0 ms (28.2 ms) | **35.24x** | Bash+Python copy vs Go //go:embed |

## 2. Эффективность Prompt Cache (две разные фичи: `csv-export` vs `dark-mode`)

| Роль | Python общий префикс | Go общий префикс | Прирост кэшируемого префикса |
|---|---:|---:|---:|
| `planner` | 16 / 33852 B (**0.1%**) | 32911 / 34068 B (**96.6%**) | **+96.5 п.п.** |
| `builder` | 16 / 16340 B (**0.1%**) | 16049 / 16955 B (**94.7%**) | **+94.6 п.п.** |
| `reviewer` | 17 / 18033 B (**0.1%**) | 17329 / 18226 B (**95.1%**) | **+95.0 п.п.** |

## 3. След в целевом репозитории (Footprint & Install)

| Вариант установки | Всего файлов | Из них `.py` | Объём в репо | Время установки (median) |
|---|---:|---:|---:|---:|
| Python (main) | 52 | **10** | 309.0 KB | 739.6 ms |
| Go orca-flow (standard) | 41 | **0** | 108.9 KB | 21.0 ms |
| Go orca-flow (minimal) | 33 | **0** | 83.8 KB | 20.7 ms |

## 4. Пиковое потребление памяти (Peak RSS)

| Команда | Python Peak RSS | Go Peak RSS | Меньше в |
|---|---:|---:|---:|
| `slop-check` | 11.80 MB | 11.67 MB | **1.01x** |
| `flow status` | 21.53 MB | 12.97 MB | **1.66x** |
