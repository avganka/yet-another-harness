package installer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/workspace"
)

var (
	makefileTargetRe       = regexp.MustCompile(`^([a-zA-Z0-9_.-]+)\s*:`)
	monorepoContainerDirs  = map[string]bool{"apps": true, "packages": true, "services": true, "libs": true, "modules": true, "infra": true, "deploy": true}
	allowlistedTaskTargets = []string{"typecheck", "lint", "vet", "check", "test-unit", "test"}
)

// DetectedChecks summarizes static routine_checks detection for a repository root.
type DetectedChecks struct {
	Checks         []string
	TimeoutSeconds int
	HeavyBuild     bool
}

// DetectRoutineChecks statically detects fast routine_checks and recommended timeout_seconds
// for root (including depth-1 and depth-2 monorepo subdirectories).
func DetectRoutineChecks(root string) DetectedChecks {
	s := inspectStackDir(root, true)
	return DetectedChecks{
		Checks:         s.routineChecks,
		TimeoutSeconds: s.timeoutSeconds,
		HeavyBuild:     s.heavyBuild,
	}
}

type stackDetection struct {
	packs          []string
	languages      []string
	packageManager string
	uiStack        []string
	browserTools   []string
	routineChecks  []string
	timeoutSeconds int
	previewCommand string
	previewURL     string
	previewTimeout int
	heavyBuild     bool
	signals        []string
}

func inspectStackDir(root string, scanMonorepo bool) stackDetection {
	var out stackDetection
	addUnique := func(dst *[]string, vals ...string) {
		for _, v := range vals {
			if v != "" && !slices.Contains(*dst, v) {
				*dst = append(*dst, v)
			}
		}
	}

	if info, err := workspace.DetectRepoKind(root, ""); err == nil {
		out.packs = core.MergePacks(out.packs, info.Packs)
		addUnique(&out.uiStack, info.UIStack...)
		addUnique(&out.browserTools, info.BrowserTools...)
	}
	addUnique(&out.languages, detectRepoLanguages(root)...)
	out.packageManager = detectPkgManager(root)

	checks, heavy := detectChecksInDir(root)
	out.routineChecks = checks
	out.heavyBuild = heavy

	if cmd, previewURL, timeout := detectPreviewInDir(root, core.HasPack(out.packs, "frontend")); cmd != "" {
		out.previewCommand = cmd
		out.previewURL = previewURL
		out.previewTimeout = timeout
	}

	// Monorepo non-git subdir probing (for single-repo monorepos like frontend/ + backend/ or apps/web + apps/api).
	if scanMonorepo {
		for _, rel := range listMonorepoSubdirs(root) {
			subPath := filepath.Join(root, filepath.FromSlash(rel))
			if info, err := workspace.DetectRepoKind(subPath, ""); err == nil {
				out.packs = core.MergePacks(out.packs, info.Packs)
				addUnique(&out.uiStack, info.UIStack...)
				addUnique(&out.browserTools, info.BrowserTools...)
			}
			addUnique(&out.languages, detectRepoLanguages(subPath)...)
			if out.packageManager == "" {
				out.packageManager = detectPkgManager(subPath)
			}
		}
		if len(out.routineChecks) == 0 {
			for _, rel := range listMonorepoSubdirs(root) {
				if !isSafeRelSubdir(rel) {
					continue
				}
				subChecks, subHeavy := detectChecksInDir(filepath.Join(root, filepath.FromSlash(rel)))
				if subHeavy {
					out.heavyBuild = true
				}
				for _, c := range subChecks {
					addUnique(&out.routineChecks, "(cd "+rel+" && "+c+")")
					if len(out.routineChecks) >= maxDetectedChecks {
						break
					}
				}
				if len(out.routineChecks) >= maxDetectedChecks {
					break
				}
			}
		}
	}

	if len(out.routineChecks) > 0 {
		if out.heavyBuild {
			out.timeoutSeconds = 180
		} else {
			out.timeoutSeconds = 120
		}
	}
	sort.Strings(out.languages)
	return out
}

func isSafeRelSubdir(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) == 0 || len(parts) > 2 {
		return false
	}
	for _, p := range parts {
		if p == "." || p == ".." || !safeSubdirNameRe.MatchString(p) {
			return false
		}
	}
	return true
}

func listDepth1NonGitDirs(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() || shouldSkipProbeDir(e.Name()) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, e.Name(), ".git")); err == nil {
			continue
		}
		dirs = append(dirs, e.Name())
	}
	sort.Strings(dirs)
	return dirs
}

func listMonorepoSubdirs(root string) []string {
	var out []string
	for _, d1 := range listDepth1NonGitDirs(root) {
		out = append(out, d1)
		if !monorepoContainerDirs[strings.ToLower(d1)] {
			continue
		}
		p1 := filepath.Join(root, d1)
		sub, err := os.ReadDir(p1)
		if err != nil {
			continue
		}
		for _, e2 := range sub {
			if !e2.IsDir() || shouldSkipProbeDir(e2.Name()) {
				continue
			}
			if _, err := os.Lstat(filepath.Join(p1, e2.Name(), ".git")); err == nil {
				continue
			}
			out = append(out, d1+"/"+e2.Name())
		}
	}
	sort.Strings(out)
	return out
}

func shouldSkipProbeDir(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(name) {
	case "node_modules", "vendor", "dist", "build", "__pycache__", "target", "coverage",
		"docs", "scripts", "assets", "images", "img", "static", "public", "bin", "obj", "out":
		return true
	}
	return false
}

func detectRepoLanguages(dir string) []string {
	var langs []string
	add := func(l string) {
		if !slices.Contains(langs, l) {
			langs = append(langs, l)
		}
	}
	if fileExists(filepath.Join(dir, "go.mod")) {
		add("go")
	}
	if fileExists(filepath.Join(dir, "tsconfig.json")) {
		add("typescript")
	} else if fileExists(filepath.Join(dir, "package.json")) {
		add("javascript")
	}
	if fileExists(filepath.Join(dir, "pyproject.toml")) || fileExists(filepath.Join(dir, "requirements.txt")) || fileExists(filepath.Join(dir, "setup.py")) {
		add("python")
	}
	if fileExists(filepath.Join(dir, "Cargo.toml")) {
		add("rust")
	}
	if fileExists(filepath.Join(dir, "pom.xml")) || fileExists(filepath.Join(dir, "build.gradle")) || fileExists(filepath.Join(dir, "build.gradle.kts")) {
		add("java/kotlin")
	}
	if fileExists(filepath.Join(dir, "Gemfile")) {
		add("ruby")
	}
	if fileExists(filepath.Join(dir, "composer.json")) {
		add("php")
	}
	if hasGlobFile(dir, "*.csproj") || hasGlobFile(dir, "*.sln") {
		add("dotnet")
	}
	if fileExists(filepath.Join(dir, "Package.swift")) {
		add("swift")
	}
	if fileExists(filepath.Join(dir, "mix.exs")) {
		add("elixir")
	}
	if hasGlobFile(dir, "*.tf") {
		add("terraform")
	}
	return langs
}

func detectNodePM(dir string) string {
	switch {
	case fileExists(filepath.Join(dir, "pnpm-lock.yaml")):
		return "pnpm"
	case fileExists(filepath.Join(dir, "yarn.lock")):
		return "yarn"
	case fileExists(filepath.Join(dir, "bun.lockb")) || fileExists(filepath.Join(dir, "bun.lock")):
		return "bun"
	case fileExists(filepath.Join(dir, "package-lock.json")) || fileExists(filepath.Join(dir, "package.json")):
		return "npm"
	default:
		return ""
	}
}

func detectPkgManager(dir string) string {
	if pm := detectNodePM(dir); pm != "" {
		return pm
	}
	switch {
	case fileExists(filepath.Join(dir, "uv.lock")):
		return "uv"
	case fileExists(filepath.Join(dir, "poetry.lock")):
		return "poetry"
	}
	return ""
}

func pmRunCmd(pm, script string) string {
	switch pm {
	case "pnpm":
		return "pnpm run " + script
	case "yarn":
		return "yarn " + script
	case "bun":
		return "bun run " + script
	default:
		if script == "test" {
			return "npm test"
		}
		return "npm run " + script
	}
}

func pmExecCmd(pm, tool string) string {
	switch pm {
	case "pnpm":
		return "pnpm exec " + tool
	case "yarn":
		return "yarn " + tool
	case "bun":
		return "bunx " + tool
	default:
		return "npx " + tool
	}
}

// detectChecksInDir synthesizes strictly allowlisted fast routine_checks for dir.
// Never copies raw script bodies or arbitrary file content into returned commands.
func detectChecksInDir(dir string) ([]string, bool) {
	var checks []string
	heavy := false
	add := func(cmd string) {
		if cmd != "" && len(checks) < maxDetectedChecks && !slices.Contains(checks, cmd) {
			checks = append(checks, cmd)
		}
	}

	// 1. Node / TypeScript / JavaScript.
	if data, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		var pkg map[string]any
		if json.Unmarshal(data, &pkg) == nil && pkg != nil {
			pm := detectNodePM(dir)
			if pm == "" {
				pm = "npm"
			}
			scripts, _ := pkg["scripts"].(map[string]any)
			hasScript := func(name string) (string, bool) {
				if scripts == nil {
					return "", false
				}
				raw, ok := scripts[name].(string)
				return strings.TrimSpace(raw), ok && strings.TrimSpace(raw) != ""
			}
			foundTypecheck := false
			for _, name := range []string{"typecheck", "type-check", "check-types", "tsc", "types:check", "types"} {
				if _, ok := hasScript(name); ok {
					add(pmRunCmd(pm, name))
					foundTypecheck = true
					break
				}
			}
			if !foundTypecheck && fileExists(filepath.Join(dir, "tsconfig.json")) && pkgHasDep(pkg, "typescript") {
				add(pmExecCmd(pm, "tsc --noEmit"))
			}
			for _, name := range []string{"lint", "lint:check", "check:lint", "eslint", "biome:check", "check"} {
				if _, ok := hasScript(name); ok {
					add(pmRunCmd(pm, name))
					break
				}
			}
			for _, name := range []string{"test:unit", "test:ci", "test:run", "test"} {
				body, ok := hasScript(name)
				if !ok {
					continue
				}
				low := strings.ToLower(body)
				if strings.Contains(low, "no test specified") {
					continue
				}
				if strings.Contains(low, "react-scripts test") {
					add("CI=true " + pmRunCmd(pm, name))
					break
				}
				if (low == "vitest" || (strings.Contains(low, "vitest") && !strings.Contains(low, " run") && !strings.Contains(low, "--run"))) && !strings.Contains(low, "--watch=false") {
					if pm == "yarn" {
						add("yarn " + name + " --run")
					} else {
						add(pmRunCmd(pm, name) + " -- --run")
					}
					break
				}
				if strings.Contains(low, "--watch") && !strings.Contains(low, "--watchall=false") && !strings.Contains(low, "--watch=false") && !strings.Contains(low, "--run") {
					continue
				}
				add(pmRunCmd(pm, name))
				break
			}
		}
	}

	// 2. Go.
	if fileExists(filepath.Join(dir, "go.mod")) {
		add("go vet ./...")
		add("go test ./...")
	}

	// 3. Rust.
	if fileExists(filepath.Join(dir, "Cargo.toml")) {
		heavy = true
		add("cargo check")
		add("cargo test")
	}

	// 4. Python.
	hasPy := fileExists(filepath.Join(dir, "pyproject.toml")) ||
		fileExists(filepath.Join(dir, "requirements.txt")) ||
		fileExists(filepath.Join(dir, "setup.py")) ||
		fileExists(filepath.Join(dir, "pytest.ini"))
	if hasPy {
		prefix := ""
		if fileExists(filepath.Join(dir, "uv.lock")) {
			prefix = "uv run "
		} else if fileExists(filepath.Join(dir, "poetry.lock")) {
			prefix = "poetry run "
		}
		pyproj, _ := os.ReadFile(filepath.Join(dir, "pyproject.toml"))
		pyprojLow := strings.ToLower(string(pyproj))
		reqs, _ := os.ReadFile(filepath.Join(dir, "requirements.txt"))
		reqsLow := strings.ToLower(string(reqs))
		reqDev, _ := os.ReadFile(filepath.Join(dir, "requirements-dev.txt"))
		reqDevLow := strings.ToLower(string(reqDev))

		if strings.Contains(pyprojLow, "[tool.ruff") || strings.Contains(pyprojLow, "\"ruff") ||
			fileExists(filepath.Join(dir, "ruff.toml")) || fileExists(filepath.Join(dir, ".ruff.toml")) {
			add(prefix + "ruff check .")
		}
		if strings.Contains(pyprojLow, "[tool.mypy") || fileExists(filepath.Join(dir, "mypy.ini")) || fileExists(filepath.Join(dir, ".mypy.ini")) {
			add(prefix + "mypy .")
		} else if strings.Contains(pyprojLow, "[tool.pyright") || fileExists(filepath.Join(dir, "pyrightconfig.json")) {
			add(prefix + "pyright")
		}
		hasPytest := strings.Contains(pyprojLow, "pytest") || strings.Contains(reqsLow, "pytest") || strings.Contains(reqDevLow, "pytest") ||
			fileExists(filepath.Join(dir, "pytest.ini")) || fileExists(filepath.Join(dir, "conftest.py")) || dirExists(filepath.Join(dir, "tests"))
		if hasPytest {
			add(prefix + "pytest")
		} else if fileExists(filepath.Join(dir, "manage.py")) {
			add(prefix + "python manage.py check")
		}
	}

	// 5. Java / Kotlin.
	if fileExists(filepath.Join(dir, "gradlew")) {
		heavy = true
		add("./gradlew test")
	} else if fileExists(filepath.Join(dir, "build.gradle")) || fileExists(filepath.Join(dir, "build.gradle.kts")) {
		heavy = true
		add("gradle test")
	} else if fileExists(filepath.Join(dir, "mvnw")) {
		heavy = true
		add("./mvnw test")
	} else if fileExists(filepath.Join(dir, "pom.xml")) {
		heavy = true
		add("mvn test")
	}

	// 6. Ruby.
	if fileExists(filepath.Join(dir, "Gemfile")) {
		if fileExists(filepath.Join(dir, ".rubocop.yml")) {
			add("bundle exec rubocop")
		}
		if dirExists(filepath.Join(dir, "spec")) {
			add("bundle exec rspec")
		} else if dirExists(filepath.Join(dir, "test")) {
			add("bundle exec rake test")
		}
	}

	// 7. PHP.
	if data, err := os.ReadFile(filepath.Join(dir, "composer.json")); err == nil {
		var comp map[string]any
		if json.Unmarshal(data, &comp) == nil && comp != nil {
			if scripts, ok := comp["scripts"].(map[string]any); ok {
				for _, name := range []string{"phpstan", "analyse", "lint", "test"} {
					if _, exists := scripts[name]; exists {
						add("composer run " + name)
					}
				}
			}
		}
		if len(checks) == 0 && (fileExists(filepath.Join(dir, "phpunit.xml")) || fileExists(filepath.Join(dir, "phpunit.xml.dist"))) {
			add("vendor/bin/phpunit")
		}
	}

	// 8. .NET / Swift / Elixir / Terraform.
	if hasGlobFile(dir, "*.sln") || hasGlobFile(dir, "*.csproj") {
		heavy = true
		add("dotnet test")
	}
	if fileExists(filepath.Join(dir, "Package.swift")) {
		heavy = true
		add("swift test")
	}
	if fileExists(filepath.Join(dir, "mix.exs")) {
		add("mix test")
	}
	if len(checks) == 0 && hasGlobFile(dir, "*.tf") {
		add("terraform validate")
	}

	// 9. Task runners fallback (Makefile / justfile / Taskfile.yml) — strictly allowlisted target names.
	if len(checks) == 0 {
		for _, cmd := range detectTaskRunnerChecks(dir) {
			add(cmd)
		}
	}

	return checks, heavy
}

func pkgHasDep(pkg map[string]any, name string) bool {
	for _, sec := range []string{"dependencies", "devDependencies", "peerDependencies"} {
		if block, ok := pkg[sec].(map[string]any); ok {
			if _, exists := block[name]; exists {
				return true
			}
		}
	}
	return false
}

func pickAllowlistedTaskCmds(runner string, found map[string]bool) []string {
	var out []string
	for _, target := range allowlistedTaskTargets {
		if found[target] {
			out = append(out, runner+" "+target)
			if len(out) >= 2 {
				break
			}
		}
	}
	return out
}

func parseColonTargets(data []byte, skipDot bool) map[string]bool {
	found := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "\t") || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "#") {
			continue
		}
		if skipDot && strings.HasPrefix(line, ".") {
			continue
		}
		if m := makefileTargetRe.FindStringSubmatch(line); len(m) == 2 {
			found[m[1]] = true
		}
	}
	return found
}

func detectTaskRunnerChecks(dir string) []string {
	if data, err := os.ReadFile(filepath.Join(dir, "Makefile")); err == nil {
		if cmds := pickAllowlistedTaskCmds("make", parseColonTargets(data, true)); len(cmds) > 0 {
			return cmds
		}
	}
	for _, jf := range []string{"justfile", "Justfile"} {
		if data, err := os.ReadFile(filepath.Join(dir, jf)); err == nil {
			if cmds := pickAllowlistedTaskCmds("just", parseColonTargets(data, false)); len(cmds) > 0 {
				return cmds
			}
		}
	}
	for _, tf := range []string{"Taskfile.yml", "Taskfile.yaml"} {
		if data, err := os.ReadFile(filepath.Join(dir, tf)); err == nil {
			inTasks := false
			found := map[string]bool{}
			for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
				trimmed := strings.TrimSpace(line)
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					continue
				}
				if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
					inTasks = trimmed == "tasks:"
					continue
				}
				if inTasks && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") {
					if name, _, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
						found[strings.TrimSpace(name)] = true
					}
				}
			}
			if cmds := pickAllowlistedTaskCmds("task", found); len(cmds) > 0 {
				return cmds
			}
		}
	}
	return nil
}

func detectPreviewInDir(dir string, isFrontend bool) (string, string, int) {
	if !isFrontend {
		return "", "", 0
	}
	defaultURL := "http://127.0.0.1:{port}"
	if data, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		var pkg map[string]any
		if json.Unmarshal(data, &pkg) == nil && pkg != nil {
			if scripts, ok := pkg["scripts"].(map[string]any); ok {
				pm := detectNodePM(dir)
				if pm == "" {
					pm = "npm"
				}
				sep := " "
				if pm == "npm" {
					sep = " -- "
				}
				for _, scriptName := range []string{"dev", "start", "preview"} {
					rawScript, _ := scripts[scriptName].(string)
					if strings.TrimSpace(rawScript) == "" {
						continue
					}
					low := strings.ToLower(rawScript)
					if strings.Contains(low, "vite") || hasGlobFile(dir, "vite.config.*") {
						return pm + " run " + scriptName + sep + "--port {port} --host 127.0.0.1 --strictPort", defaultURL, 30
					}
					if strings.Contains(low, "next ") || strings.HasPrefix(low, "next") || hasGlobFile(dir, "next.config.*") {
						return pm + " run " + scriptName + sep + "-p {port} -H 127.0.0.1", defaultURL, 45
					}
					if strings.Contains(low, "astro") || strings.Contains(low, "nuxt") || hasGlobFile(dir, "astro.config.*") || hasGlobFile(dir, "nuxt.config.*") {
						return pm + " run " + scriptName + sep + "--port {port} --host 127.0.0.1", defaultURL, 45
					}
					if strings.Contains(low, "ng serve") || fileExists(filepath.Join(dir, "angular.json")) {
						return pm + " run " + scriptName + sep + "--port {port} --host 127.0.0.1", defaultURL, 60
					}
					return pm + " run " + scriptName, defaultURL, 30
				}
			}
		}
	}
	return "", "", 0
}
