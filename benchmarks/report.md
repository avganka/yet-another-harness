# Бенчмарк: Python (`main`) vs Go (`orca-flow`)

- **Платформа:** darwin/arm64 (12 CPUs), go1.26.5
- **Сравнение:** Python `main (8285df7)` vs Go `HEAD (a174652)` (бинарник `10.5 MB`, 0 внешних зависимостей)

## 1. Скорость выполнения (Wall-clock, медиана / p95)

| Сценарий | Python median (p95) | Go median (p95) | Ускорение | Примечание |
|---|---:|---:|---:|---|
| CLI cold start: slop-check (80 lines) | 29.6 ms (30.9 ms) | 7.3 ms (11.7 ms) | **4.08x** | Process startup + regex scan |
| CLI: flow status (flock + git + JSON) | 82.4 ms (86.4 ms) | 25.7 ms (27.8 ms) | **3.20x** | Locked state read |
| Single-repo gates check (15 commits diff + check) | 83.0 ms (87.4 ms) | 42.7 ms (47.2 ms) | **1.94x** | Secrets scan + routine check |
| Multi-repo gates (4 services × 250ms checks + secrets, cold CLI) | 1215.5 ms (1221.8 ms) | 319.4 ms (320.5 ms) | **3.81x** | Both cold CLI: sequential Python vs parallel Go goroutines |
| Multi-repo finish-plan (git merge-tree × 4, cold CLI) | 970.3 ms (1008.9 ms) | 444.3 ms (470.2 ms) | **2.18x** | Both cold CLI: sequential Python vs parallel Go |
| Git pre-commit guardrail (feature branch commit) | 31.8 ms (233.8 ms) | 40.6 ms (236.7 ms) | **0.78x** | Go adds reviewing-stage check in pure bash |
| Fresh project install (standard, --no-commit) | 801.2 ms (835.4 ms) | 23.2 ms (24.2 ms) | **34.49x** | Bash+Python copy vs Go //go:embed |

## 2. Эффективность Prompt Cache (две разные фичи: `csv-export` vs `dark-mode`)

| Роль | Python общий префикс | Go общий префикс | Прирост кэшируемого префикса |
|---|---:|---:|---:|
| `planner` | 16 / 33856 B (**0.1%**) | 32911 / 34069 B (**96.6%**) | **+96.5 п.п.** |
| `builder` | 16 / 16341 B (**0.1%**) | 16049 / 16956 B (**94.7%**) | **+94.6 п.п.** |
| `reviewer` | 17 / 18034 B (**0.1%**) | 17329 / 18227 B (**95.1%**) | **+95.0 п.п.** |

## 3. След в целевом репозитории (Footprint & Install)

| Вариант установки | Всего файлов | Из них `.py` | Объём в репо | Время установки (median) |
|---|---:|---:|---:|---:|
| Python (main) | 52 | **10** | 309.0 KB | 801.2 ms |
| Go orca-flow (standard) | 41 | **0** | 108.9 KB | 23.2 ms |
| Go orca-flow (minimal) | 33 | **0** | 83.8 KB | 21.0 ms |

## 4. Пиковое потребление памяти (Peak RSS)

| Команда | Python Peak RSS | Go Peak RSS | Меньше в |
|---|---:|---:|---:|
| `slop-check` | 11.88 MB | 11.80 MB | **1.01x** |
| `flow status` | 21.97 MB | 12.56 MB | **1.75x** |
