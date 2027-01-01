package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"yah/internal/core"
)

const (
	ConfigName               = "workspace.json"
	LocalConfigName          = "workspace.local.json"
	DefaultReposDir          = "repos"
	WorkspaceRepoName        = "workspace"
	ServicesDoc              = "docs/workspace-services.md"
	SkillOwnerMarker         = ".yah-workspace-owner"
	DefaultLargeThreshold    = 15
	DefaultWorkerConcurrency = 8
)

var (
	ServiceProfileFiles = []string{
		"ARCHITECTURE.md",
		"AGENTS.md",
		"CODING_STANDARDS.md",
		"GLOSSARY.md",
		"DESIGN.md",
		".yah.json",
	}
	ValidRepoKinds = []string{"frontend", "backend", "ios", "android", "devops", "service", "auto"}
	CoreSkillNames = map[string]bool{
		"backend-safety": true,
		"builder":        true,
		"council":        true,
		"de-slop":        true,
		"migrate":        true,
		"orchestrator":   true,
		"planner":        true,
		"project-init":   true,
		"researcher":     true,
		"retro":          true,
		"reviewer":       true,
		"test-cull":      true,
		"ui-design":      true,
	}
	frontendPackages = map[string]string{
		"react":                "react",
		"react-dom":            "react",
		"next":                 "nextjs",
		"vue":                  "vue",
		"nuxt":                 "nuxt",
		"svelte":               "svelte",
		"@sveltejs/kit":        "sveltekit",
		"solid-js":             "solid",
		"astro":                "astro",
		"@angular/core":        "angular",
		"preact":               "preact",
		"@builder.io/qwik":     "qwik",
		"lit":                  "lit",
		"@remix-run/react":     "remix",
		"react-router":         "react-router",
		"gatsby":               "gatsby",
		"vite":                 "vite",
		"tailwindcss":          "tailwind",
		"@tailwindcss/vite":    "tailwind",
		"@tailwindcss/postcss": "tailwind",
		"@mui/material":        "mui",
		"@chakra-ui/react":     "chakra-ui",
		"antd":                 "antd",
		"storybook":            "storybook",
		"@storybook/react":     "storybook",
		"@storybook/vue3":      "storybook",
	}
	browserTestPackages = map[string]string{
		"playwright":       "playwright",
		"@playwright/test": "playwright",
		"cypress":          "cypress",
	}
	backendNodePackages = map[string]bool{
		"@nestjs/core":    true,
		"@nestjs/common":  true,
		"express":         true,
		"fastify":         true,
		"koa":             true,
		"hono":            true,
		"@hapi/hapi":      true,
		"prisma":          true,
		"@prisma/client":  true,
		"typeorm":         true,
		"drizzle-orm":     true,
		"sequelize":       true,
		"mongoose":        true,
		"bullmq":          true,
	}
	backendGoMarkers = []string{
		"github.com/gin-gonic/gin",
		"github.com/labstack/echo",
		"github.com/gofiber/fiber",
		"github.com/go-chi/chi",
		"github.com/gorilla/mux",
		"google.golang.org/grpc",
		"github.com/jackc/pgx",
		"gorm.io/gorm",
		"github.com/jmoiron/sqlx",
		"entgo.io/ent",
		"github.com/99designs/gqlgen",
		"github.com/segmentio/kafka-go",
		"github.com/nats-io/nats.go",
		"github.com/rabbitmq/amqp091-go",
		"github.com/redis/go-redis",
	}
	backendPyMarkers = []string{
		"fastapi",
		"django",
		"flask",
		"starlette",
		"aiohttp",
		"tornado",
		"litestar",
		"sqlalchemy",
		"alembic",
		"celery",
		"dramatiq",
		"asyncpg",
		"psycopg",
	}
	backendRustMarkers = []string{
		"actix-web",
		"axum",
		"rocket",
		"warp",
		"tonic",
		"sqlx",
		"diesel",
		"sea-orm",
	}
	backendJVMMarkers = []string{
		"spring-boot",
		"io.ktor",
		"quarkus",
		"micronaut",
	}
	androidGradleMarkers = []string{
		"com.android.application",
		"com.android.library",
		"com.android.dynamic-feature",
	}
	frontendConfigGlobs = []struct {
		pattern string
		tag     string
	}{
		{"next.config.*", "nextjs"},
		{"nuxt.config.*", "nuxt"},
		{"svelte.config.*", "svelte"},
		{"astro.config.*", "astro"},
		{"vite.config.*", "vite"},
		{"tailwind.config.*", "tailwind"},
		{"angular.json", "angular"},
		{"index.html", "html"},
		{"src/index.html", "html"},
		{"public/index.html", "html"},
	}
	repoNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	shaRe      = regexp.MustCompile(`^[a-f0-9]{7,64}$`)
	listSplit  = regexp.MustCompile(`[,;]+`)
)

// RepoEntry describes one repository registered in workspace.json (after local overrides).
type RepoEntry struct {
	Name                string   `json:"name"`
	Path                string   `json:"path"`
	MainPath            string   `json:"main_path"`
	DefaultBranch       string   `json:"default_branch"`
	Kind                string   `json:"kind,omitempty"`
	Domain              string   `json:"domain,omitempty"`
	Summary             string   `json:"summary,omitempty"`
	Tags                []string `json:"tags,omitempty"`
	DependsOn           []string `json:"depends_on,omitempty"`
	RoutineChecks       []string `json:"routine_checks,omitempty"`
	TimeoutSeconds      int      `json:"timeout_seconds"`
	PreviewCommand      string   `json:"preview_command,omitempty"`
	PreviewURL          string   `json:"preview_url,omitempty"`
	PreviewReadyTimeout int      `json:"preview_ready_timeout,omitempty"`
	HooksManaged        bool     `json:"hooks_managed,omitempty"`
}

// Config is the resolved workspace.json + workspace.local.json model.
type Config struct {
	ReposDir          string               `json:"repos_dir"`
	BaseDir           string               `json:"base_dir"`
	DefaultBranch     string               `json:"default_branch"`
	MountMode         string               `json:"mount_mode,omitempty"`
	PromptMode        string               `json:"prompt_mode,omitempty"`
	SyncServiceSkills string               `json:"sync_service_skills,omitempty"`
	LargeThreshold    int                  `json:"large_threshold,omitempty"`
	Repos             map[string]RepoEntry `json:"repos"`
}

// EffectiveLargeThreshold returns the repository count above which large-workspace
// optimizations (lazy mount, compact prompts, compact services table, no root skill sync) activate in "auto" mode.
func (c Config) EffectiveLargeThreshold() int {
	if c.LargeThreshold > 0 {
		return c.LargeThreshold
	}
	return DefaultLargeThreshold
}

// IsLarge reports whether the workspace exceeds the large-workspace threshold.
func (c Config) IsLarge() bool {
	return len(c.Repos) > c.EffectiveLargeThreshold()
}

// EffectiveMountMode resolves mount_mode ("auto" | "eager" | "lazy") into "eager" or "lazy".
// In "auto" (default): <= LargeThreshold repos use "eager" (deterministic clean repos/<name> worktrees),
// and > LargeThreshold repos use "lazy" (on-demand mounting + clean-ref CLI reads).
func (c Config) EffectiveMountMode() string {
	switch strings.ToLower(strings.TrimSpace(c.MountMode)) {
	case "eager":
		return "eager"
	case "lazy":
		return "lazy"
	default:
		if c.IsLarge() {
			return "lazy"
		}
		return "eager"
	}
}

// EffectivePromptMode resolves prompt_mode ("auto" | "full" | "compact") into "full" or "compact".
func (c Config) EffectivePromptMode() string {
	switch strings.ToLower(strings.TrimSpace(c.PromptMode)) {
	case "full":
		return "full"
	case "compact":
		return "compact"
	default:
		if c.IsLarge() {
			return "compact"
		}
		return "full"
	}
}

// EffectiveSyncServiceSkills resolves sync_service_skills ("auto" | "always" | "never").
func (c Config) EffectiveSyncServiceSkills() bool {
	switch strings.ToLower(strings.TrimSpace(c.SyncServiceSkills)) {
	case "always":
		return true
	case "never":
		return false
	default:
		return !c.IsLarge()
	}
}

// RepoKindInfo holds repository kind and domain pack detection results.
type RepoKindInfo struct {
	Kind         string   `json:"kind"`
	IsFrontend   bool     `json:"is_frontend"`
	KindSource   string   `json:"kind_source"`
	Packs        []string `json:"packs,omitempty"`
	UIStack      []string `json:"ui_stack"`
	BrowserTools []string `json:"browser_tools"`
	HasDesignDoc bool     `json:"has_design_doc"`
	Signals      []string `json:"signals"`
}

// ValidateRepoKind validates an optional kind override.
func ValidateRepoKind(kind string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(kind))
	if normalized == "" {
		return "", nil
	}
	for _, allowed := range ValidRepoKinds {
		if normalized == allowed {
			return normalized, nil
		}
	}
	return "", fmt.Errorf("Недопустимый kind «%s»: ожидается одно из (%s).", kind, strings.Join(ValidRepoKinds, ", "))
}

// DetectRepoKind detects whether repoPath is a frontend/UI repository from files & package.json.
func DetectRepoKind(repoPath string, configuredKind string) (RepoKindInfo, error) {
	override, err := ValidateRepoKind(configuredKind)
	if err != nil {
		return RepoKindInfo{}, err
	}
	uiStack := []string{}
	browserTools := []string{}
	signals := []string{}

	addUnique := func(dst *[]string, val string) {
		for _, cur := range *dst {
			if cur == val {
				return
			}
		}
		*dst = append(*dst, val)
	}

	hasDesignDoc := isFile(filepath.Join(repoPath, "DESIGN.md"))
	if hasDesignDoc {
		addUnique(&signals, "DESIGN.md")
	}

	var nodeDeps []string
	pkgFile := filepath.Join(repoPath, "package.json")
	if data, err := os.ReadFile(pkgFile); err == nil {
		var pkg map[string]any
		if json.Unmarshal(data, &pkg) == nil && pkg != nil {
			deps := map[string]struct{}{}
			for _, sec := range []string{"dependencies", "devDependencies", "peerDependencies"} {
				if block, ok := pkg[sec].(map[string]any); ok {
					for dep := range block {
						deps[dep] = struct{}{}
					}
				}
			}
			nodeDeps = make([]string, 0, len(deps))
			for dep := range deps {
				nodeDeps = append(nodeDeps, dep)
			}
			sort.Strings(nodeDeps)
			for _, dep := range nodeDeps {
				if tag, ok := frontendPackages[dep]; ok {
					addUnique(&uiStack, tag)
					addUnique(&signals, "package.json:"+dep)
				} else if strings.HasPrefix(dep, "@radix-ui/") {
					addUnique(&uiStack, "radix-ui")
					addUnique(&signals, "package.json:@radix-ui/*")
				}
				if tool, ok := browserTestPackages[dep]; ok {
					addUnique(&browserTools, tool)
				}
			}
		}
	}

	if isDir(repoPath) {
		for _, item := range frontendConfigGlobs {
			matched := false
			if strings.Contains(item.pattern, "*") {
				if matches, err := filepath.Glob(filepath.Join(repoPath, item.pattern)); err == nil {
					for _, m := range matches {
						if isFile(m) {
							matched = true
							break
						}
					}
				}
			} else {
				matched = isFile(filepath.Join(repoPath, item.pattern))
			}
			if matched {
				addUnique(&uiStack, item.tag)
				addUnique(&signals, item.pattern)
			}
		}
	}

	detectedPacks := detectDomainPacks(repoPath, len(signals) > 0, nodeDeps)

	var kind, source string
	var isFrontend bool
	var packs []string
	if override != "" && override != "auto" {
		kind = override
		isFrontend = kind == "frontend"
		source = "config"
		if core.IsBuiltinPack(kind) {
			packs = []string{kind}
		} else {
			for _, p := range detectedPacks {
				if p != "frontend" {
					packs = append(packs, p)
				}
			}
		}
	} else {
		source = "auto"
		packs = detectedPacks
		isFrontend = core.HasPack(packs, "frontend")
		switch {
		case isFrontend:
			kind = "frontend"
		case len(packs) == 1:
			kind = packs[0]
		case core.HasPack(packs, "backend"):
			kind = "backend"
		default:
			kind = "service"
		}
	}

	return RepoKindInfo{
		Kind:         kind,
		IsFrontend:   isFrontend,
		KindSource:   source,
		Packs:        packs,
		UIStack:      uiStack,
		BrowserTools: browserTools,
		HasDesignDoc: hasDesignDoc,
		Signals:      signals,
	}, nil
}

func fileContainsAny(path string, markers []string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	low := strings.ToLower(string(data))
	for _, m := range markers {
		if strings.Contains(low, strings.ToLower(m)) {
			return true
		}
	}
	return false
}

func hasGlobMatch(root, pattern string, wantDir bool) bool {
	matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pattern)))
	if err != nil {
		return false
	}
	for _, m := range matches {
		if wantDir {
			if isDir(m) {
				return true
			}
		} else if isFile(m) {
			return true
		}
	}
	return false
}

func hasAppManifest(repoPath string) bool {
	for _, f := range []string{
		"go.mod",
		"package.json",
		"pyproject.toml",
		"requirements.txt",
		"setup.py",
		"Cargo.toml",
		"pom.xml",
		"build.gradle",
		"build.gradle.kts",
		"Gemfile",
		"composer.json",
		"Package.swift",
		"mix.exs",
	} {
		if isFile(filepath.Join(repoPath, f)) {
			return true
		}
	}
	return hasGlobMatch(repoPath, "*.csproj", false) || hasGlobMatch(repoPath, "*.sln", false)
}

// detectDomainPacks detects built-in engineering packs (backend, frontend, ios, android, devops).
// Bare language manifests without server/DB/API markers return empty (so CLI tools/libraries stay pack-free).
// Bare Dockerfile / CI workflow files do NOT trigger devops on regular app repos.
func detectDomainPacks(repoPath string, hasFrontendSignals bool, nodeDeps []string) []string {
	if !isDir(repoPath) {
		return nil
	}
	var packs []string
	add := func(p string) {
		if !core.HasPack(packs, p) {
			packs = append(packs, p)
		}
	}

	if hasFrontendSignals {
		add("frontend")
	}

	// Android detection (checked before JVM backend so Android Gradle is not misclassified as backend).
	isAndroid := isFile(filepath.Join(repoPath, "AndroidManifest.xml")) ||
		isFile(filepath.Join(repoPath, "app", "src", "main", "AndroidManifest.xml")) ||
		fileContainsAny(filepath.Join(repoPath, "build.gradle"), androidGradleMarkers) ||
		fileContainsAny(filepath.Join(repoPath, "build.gradle.kts"), androidGradleMarkers) ||
		fileContainsAny(filepath.Join(repoPath, "app", "build.gradle"), androidGradleMarkers) ||
		fileContainsAny(filepath.Join(repoPath, "app", "build.gradle.kts"), androidGradleMarkers)
	if isAndroid {
		add("android")
	}

	// iOS detection.
	isIOS := hasGlobMatch(repoPath, "*.xcodeproj", true) ||
		hasGlobMatch(repoPath, "*.xcworkspace", true) ||
		isFile(filepath.Join(repoPath, "Podfile")) ||
		fileContainsAny(filepath.Join(repoPath, "Package.swift"), []string{".ios(", "uikit", "swiftui"})
	if isIOS {
		add("ios")
	}

	// Backend detection: requires real server / DB / API markers (not a bare go.mod/Cargo.toml/pyproject.toml).
	isBackend := fileContainsAny(filepath.Join(repoPath, "go.mod"), backendGoMarkers) ||
		fileContainsAny(filepath.Join(repoPath, "pyproject.toml"), backendPyMarkers) ||
		fileContainsAny(filepath.Join(repoPath, "requirements.txt"), backendPyMarkers) ||
		fileContainsAny(filepath.Join(repoPath, "Cargo.toml"), backendRustMarkers) ||
		(!isAndroid && (fileContainsAny(filepath.Join(repoPath, "pom.xml"), backendJVMMarkers) ||
			fileContainsAny(filepath.Join(repoPath, "build.gradle"), backendJVMMarkers) ||
			fileContainsAny(filepath.Join(repoPath, "build.gradle.kts"), backendJVMMarkers))) ||
		isDir(filepath.Join(repoPath, "migrations")) ||
		isDir(filepath.Join(repoPath, "alembic")) ||
		isDir(filepath.Join(repoPath, "prisma")) ||
		isFile(filepath.Join(repoPath, "prisma", "schema.prisma")) ||
		isFile(filepath.Join(repoPath, "openapi.yaml")) ||
		isFile(filepath.Join(repoPath, "openapi.yml")) ||
		isFile(filepath.Join(repoPath, "openapi.json")) ||
		isFile(filepath.Join(repoPath, "swagger.yaml")) ||
		isFile(filepath.Join(repoPath, "swagger.yml")) ||
		isFile(filepath.Join(repoPath, "api", "openapi.yaml")) ||
		isFile(filepath.Join(repoPath, "api", "openapi.yml")) ||
		hasGlobMatch(repoPath, "*.proto", false) ||
		isDir(filepath.Join(repoPath, "proto")) ||
		isDir(filepath.Join(repoPath, "protos")) ||
		hasGlobMatch(repoPath, "*.graphql", false) ||
		isDir(filepath.Join(repoPath, "graphql"))
	if !isBackend {
		for _, dep := range nodeDeps {
			if backendNodePackages[dep] || strings.HasPrefix(dep, "@nestjs/") {
				isBackend = true
				break
			}
		}
	}
	if isBackend {
		add("backend")
	}

	// DevOps detection:
	// 1. Unambiguous IaC / K8s / config-management markers (always devops).
	isDevOps := hasGlobMatch(repoPath, "*.tf", false) ||
		isFile(filepath.Join(repoPath, "terragrunt.hcl")) ||
		isFile(filepath.Join(repoPath, "Chart.yaml")) ||
		isFile(filepath.Join(repoPath, "helmfile.yaml")) ||
		isFile(filepath.Join(repoPath, "helmfile.yml")) ||
		isFile(filepath.Join(repoPath, "kustomization.yaml")) ||
		isFile(filepath.Join(repoPath, "kustomization.yml")) ||
		isFile(filepath.Join(repoPath, "ansible.cfg")) ||
		isFile(filepath.Join(repoPath, "playbook.yml")) ||
		isFile(filepath.Join(repoPath, "playbook.yaml")) ||
		isFile(filepath.Join(repoPath, "Pulumi.yaml")) ||
		isFile(filepath.Join(repoPath, "Pulumi.yml")) ||
		hasGlobMatch(repoPath, "*.pkr.hcl", false) ||
		isFile(filepath.Join(repoPath, "Vagrantfile")) ||
		hasGlobMatch(repoPath, "*.nomad", false) ||
		hasGlobMatch(repoPath, "*.nomad.hcl", false) ||
		isDir(filepath.Join(repoPath, "terraform")) ||
		isDir(filepath.Join(repoPath, "helm")) ||
		isDir(filepath.Join(repoPath, "charts")) ||
		isDir(filepath.Join(repoPath, "k8s")) ||
		isDir(filepath.Join(repoPath, "kubernetes")) ||
		isDir(filepath.Join(repoPath, "ansible")) ||
		isDir(filepath.Join(repoPath, "packer"))

	// 2. Edge / reverse-proxy / observability configs when no app domain pack was detected.
	if !isDevOps && len(packs) == 0 {
		isDevOps = isFile(filepath.Join(repoPath, "Caddyfile")) ||
			hasGlobMatch(repoPath, "*.caddy", false) ||
			hasGlobMatch(repoPath, "sites/*.caddy", false) ||
			isFile(filepath.Join(repoPath, "traefik.yml")) ||
			isFile(filepath.Join(repoPath, "traefik.yaml")) ||
			isFile(filepath.Join(repoPath, "traefik.toml")) ||
			isFile(filepath.Join(repoPath, "haproxy.cfg")) ||
			isFile(filepath.Join(repoPath, "envoy.yaml")) ||
			isFile(filepath.Join(repoPath, "envoy.yml")) ||
			isFile(filepath.Join(repoPath, "prometheus.yml")) ||
			isFile(filepath.Join(repoPath, "prometheus.yaml")) ||
			isFile(filepath.Join(repoPath, "alertmanager.yml")) ||
			isFile(filepath.Join(repoPath, "alertmanager.yaml"))
	}

	// 3. Pure-infra Compose / Nginx / systemd stacks (only when no app manifest or other pack exists,
	//    so regular app or CLI repos with a dev docker-compose.yml or Dockerfile stay unaffected).
	if !isDevOps && len(packs) == 0 && !hasAppManifest(repoPath) {
		isDevOps = isFile(filepath.Join(repoPath, "docker-compose.yml")) ||
			isFile(filepath.Join(repoPath, "docker-compose.yaml")) ||
			isFile(filepath.Join(repoPath, "compose.yml")) ||
			isFile(filepath.Join(repoPath, "compose.yaml")) ||
			isFile(filepath.Join(repoPath, "nginx.conf")) ||
			hasGlobMatch(repoPath, "conf.d/*.conf", false) ||
			hasGlobMatch(repoPath, "*.service", false)
	}
	if isDevOps {
		add("devops")
	}

	sort.Strings(packs)
	return packs
}

// ConfigPath returns <root>/workspace.json.
func ConfigPath(root string) string {
	return filepath.Join(root, ConfigName)
}

// IsWorkspace reports whether root contains a workspace.json file.
func IsWorkspace(root string) bool {
	return isFile(ConfigPath(root))
}

// MainCheckout returns the primary checkout path of the Git repo containing root.
func MainCheckout(ctx context.Context, git core.GitRunner, root string) (string, error) {
	resolved := resolveClean(root)
	// Fast path: if <root>/.git is a regular directory (primary checkout), avoid spawning git.
	if info, err := os.Stat(filepath.Join(resolved, ".git")); err == nil && info.IsDir() {
		return resolved, nil
	}
	raw, err := git.RunRaw(ctx, resolved, "worktree", "list", "--porcelain", "-z")
	if err == nil {
		first := strings.SplitN(raw, "\x00", 2)[0]
		if strings.HasPrefix(first, "worktree ") {
			return resolveClean(strings.TrimPrefix(first, "worktree ")), nil
		}
	}
	top, err := git.Run(ctx, resolved, "rev-parse", "--show-toplevel")
	if err != nil {
		return resolved, nil
	}
	return resolveClean(top), nil
}

func validateReposDir(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", errors.New("Поле repos_dir в workspace.json должно быть непустой строкой.")
	}
	if filepath.IsAbs(value) || value == "." || value == "./" {
		return "", fmt.Errorf("Недопустимый repos_dir в workspace.json: %s", value)
	}
	for _, part := range strings.Split(filepath.ToSlash(value), "/") {
		if part == ".." {
			return "", fmt.Errorf("Недопустимый repos_dir в workspace.json: %s", value)
		}
	}
	return strings.Trim(value, "/"), nil
}

func validateRepoName(name string, allowReserved bool) (string, error) {
	if !repoNameRe.MatchString(name) {
		return "", fmt.Errorf("Недопустимое имя репозитория «%s»: используй строчные латинские буквы, цифры, '.', '_' или '-'.", name)
	}
	if !allowReserved && name == WorkspaceRepoName {
		return "", fmt.Errorf("Имя «%s» зарезервировано для корня workspace. Укажи другое имя сервиса (--name).", WorkspaceRepoName)
	}
	return name, nil
}

// LoadConfig loads workspace.json merged with optional workspace.local.json overrides.
func LoadConfig(ctx context.Context, git core.GitRunner, root string) (Config, error) {
	resolvedRoot := resolveClean(root)
	cfgFile := ConfigPath(resolvedRoot)
	if !isFile(cfgFile) {
		return Config{}, fmt.Errorf("Не найден %s в %s.", ConfigName, resolvedRoot)
	}
	data, err := os.ReadFile(cfgFile)
	if err != nil {
		return Config{}, err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return Config{}, fmt.Errorf("Неверный формат %s: ожидается JSON-объект.", ConfigName)
	}
	reposDirRaw := DefaultReposDir
	if v, ok := raw["repos_dir"]; ok {
		s, ok := v.(string)
		if !ok {
			return Config{}, errors.New("Поле repos_dir в workspace.json должно быть непустой строкой.")
		}
		reposDirRaw = s
	}
	reposDir, err := validateReposDir(reposDirRaw)
	if err != nil {
		return Config{}, err
	}
	rawRepos, ok := raw["repos"].(map[string]any)
	if raw["repos"] != nil && !ok {
		return Config{}, fmt.Errorf("Поле repos в %s должно быть объектом.", ConfigName)
	}
	if rawRepos == nil {
		rawRepos = map[string]any{}
	}

	baseDir, _ := MainCheckout(ctx, git, resolvedRoot)
	localOverride := map[string]any{}
	for _, candidate := range []string{filepath.Join(resolvedRoot, LocalConfigName), filepath.Join(baseDir, LocalConfigName)} {
		if isFile(candidate) {
			if ldata, lerr := os.ReadFile(candidate); lerr == nil {
				var loaded map[string]any
				if json.Unmarshal(ldata, &loaded) == nil && loaded != nil {
					if nested, ok := loaded["repos"].(map[string]any); ok {
						localOverride = nested
					} else {
						localOverride = loaded
					}
				}
			}
			break
		}
	}

	// Single source of truth for default_branch: .yah.json (git.default_branch) -> workspace.json -> "main".
	wsDefaultBranch := workspaceDefaultBranch(resolvedRoot, raw)

	repos := make(map[string]RepoEntry, len(rawRepos))
	for name, entryVal := range rawRepos {
		if _, err := validateRepoName(name, false); err != nil {
			return Config{}, err
		}
		var entry map[string]any
		switch v := entryVal.(type) {
		case string:
			entry = map[string]any{"path": v}
		case map[string]any:
			entry = make(map[string]any, len(v))
			for k, val := range v {
				entry[k] = val
			}
		default:
			return Config{}, fmt.Errorf("Для репозитория «%s» в %s нужен параметр path.", name, ConfigName)
		}
		localOverrideBranch := ""
		if ov, exists := localOverride[name]; exists {
			switch ovVal := ov.(type) {
			case map[string]any:
				if b, ok := ovVal["default_branch"].(string); ok && strings.TrimSpace(b) != "" {
					localOverrideBranch = strings.TrimSpace(b)
				}
				for k, val := range ovVal {
					entry[k] = val
				}
			case string:
				entry["path"] = ovVal
			}
		}
		pathStr, _ := entry["path"].(string)
		if strings.TrimSpace(pathStr) == "" {
			return Config{}, fmt.Errorf("Для репозитория «%s» в %s нужен параметр path.", name, ConfigName)
		}
		expanded := expandUser(pathStr)
		var mainPath string
		if filepath.IsAbs(expanded) {
			mainPath = resolveClean(expanded)
		} else {
			mainPath = resolveClean(filepath.Join(baseDir, expanded))
		}
		// Precedence: workspace.local.json override -> <service>/.yah.json (git.default_branch) -> workspace.json entry -> workspace default_branch.
		defBranch := ""
		if localOverrideBranch != "" {
			defBranch = localOverrideBranch
		}
		if defBranch == "" {
			if svcGate, serr := core.LoadGateConfig(mainPath); serr == nil && svcGate.Git != nil {
				defBranch = strings.TrimSpace(svcGate.Git.DefaultBranch)
			}
		}
		if defBranch == "" {
			if v, ok := entry["default_branch"].(string); ok && strings.TrimSpace(v) != "" {
				defBranch = strings.TrimSpace(v)
			}
		}
		if defBranch == "" {
			defBranch = wsDefaultBranch
		}
		kindStr, _ := entry["kind"].(string)
		kind, err := ValidateRepoKind(kindStr)
		if err != nil {
			return Config{}, err
		}
		timeout := 120
		if f, ok := entry["timeout_seconds"].(float64); ok && int(f) > 0 {
			timeout = int(f)
		}
		var checks []string
		if arr, ok := entry["routine_checks"].([]any); ok {
			for _, item := range arr {
				if s, ok := item.(string); ok {
					checks = append(checks, s)
				}
			}
		}
		previewCmd, _ := entry["preview_command"].(string)
		previewURL, _ := entry["preview_url"].(string)
		previewTimeout := 0
		if f, ok := entry["preview_ready_timeout"].(float64); ok && int(f) > 0 {
			previewTimeout = int(f)
		}
		hooksManaged, _ := entry["hooks_managed"].(bool)
		domainStr, _ := entry["domain"].(string)
		summaryStr, _ := entry["summary"].(string)
		tags := parseStringSlice(entry["tags"])
		dependsOn := parseStringSlice(entry["depends_on"])

		repos[name] = RepoEntry{
			Name:                name,
			Path:                pathStr,
			MainPath:            mainPath,
			DefaultBranch:       defBranch,
			Kind:                kind,
			Domain:              strings.TrimSpace(domainStr),
			Summary:             strings.TrimSpace(summaryStr),
			Tags:                tags,
			DependsOn:           dependsOn,
			RoutineChecks:       checks,
			TimeoutSeconds:      timeout,
			PreviewCommand:      previewCmd,
			PreviewURL:          previewURL,
			PreviewReadyTimeout: previewTimeout,
			HooksManaged:        hooksManaged,
		}
	}

	mountMode, err := parseEnumField(raw, "mount_mode", []string{"auto", "eager", "lazy"})
	if err != nil {
		return Config{}, err
	}
	promptMode, err := parseEnumField(raw, "prompt_mode", []string{"auto", "full", "compact"})
	if err != nil {
		return Config{}, err
	}
	syncSkillsMode, err := parseEnumField(raw, "sync_service_skills", []string{"auto", "always", "never"})
	if err != nil {
		return Config{}, err
	}
	largeThreshold := 0
	if v, ok := raw["large_threshold"]; ok {
		if f, ok := v.(float64); ok && int(f) > 0 {
			largeThreshold = int(f)
		} else {
			return Config{}, fmt.Errorf("Поле large_threshold в %s должно быть положительным целым числом.", ConfigName)
		}
	}
	return Config{
		ReposDir:          reposDir,
		BaseDir:           baseDir,
		DefaultBranch:     wsDefaultBranch,
		MountMode:         mountMode,
		PromptMode:        promptMode,
		SyncServiceSkills: syncSkillsMode,
		LargeThreshold:    largeThreshold,
		Repos:             repos,
	}, nil
}

func parseStringSlice(raw any) []string {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]string, 0, len(arr))
	seen := map[string]bool{}
	for _, item := range arr {
		if s, ok := item.(string); ok {
			trimmed := strings.TrimSpace(s)
			if trimmed != "" && !seen[trimmed] {
				seen[trimmed] = true
				out = append(out, trimmed)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseEnumField(raw map[string]any, field string, allowed []string) (string, error) {
	v, ok := raw[field]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("Поле %s в %s должно быть строкой (%s).", field, ConfigName, strings.Join(allowed, ", "))
	}
	norm := strings.ToLower(strings.TrimSpace(s))
	if norm == "" {
		return "", nil
	}
	for _, a := range allowed {
		if norm == a {
			return norm, nil
		}
	}
	return "", fmt.Errorf("Недопустимое значение %s=%q в %s: ожидается одно из (%s).", field, s, ConfigName, strings.Join(allowed, ", "))
}

// RepoWorktreePath returns the checkout directory inside the workspace for a repo name.
func RepoWorktreePath(root string, cfg Config, name string) string {
	if name == WorkspaceRepoName {
		return resolveClean(root)
	}
	return resolveClean(filepath.Join(root, cfg.ReposDir, name))
}

// ParseAffectedRepos parses comma/semicolon-separated repo names from spec.md.
func ParseAffectedRepos(value string, cfg *Config) ([]string, error) {
	parts := listSplit.Split(value, -1)
	var seen []string
	seenSet := map[string]bool{}
	for _, raw := range parts {
		name := strings.Trim(strings.TrimSpace(raw), "`")
		if name == "" {
			continue
		}
		if _, err := validateRepoName(name, true); err != nil {
			return nil, err
		}
		if cfg != nil && name != WorkspaceRepoName {
			if _, ok := cfg.Repos[name]; !ok {
				known := make([]string, 0, len(cfg.Repos)+1)
				for k := range cfg.Repos {
					known = append(known, k)
				}
				known = append(known, WorkspaceRepoName)
				sort.Strings(known)
				return nil, fmt.Errorf("Репозиторий «%s» не найден в %s. Доступны: %s.", name, ConfigName, strings.Join(known, ", "))
			}
		}
		if !seenSet[name] {
			seenSet[name] = true
			seen = append(seen, name)
		}
	}
	if len(seen) == 0 {
		return nil, errors.New("Укажи хотя бы один репозиторий в поле «Затронутые репозитории».")
	}
	return seen, nil
}

// ParseRepoSHAs parses "repo-a:<sha>, repo-b:<sha>" into a map.
func ParseRepoSHAs(value string) (map[string]string, error) {
	parts := listSplit.Split(value, -1)
	result := map[string]string{}
	for _, raw := range parts {
		item := strings.Trim(strings.TrimSpace(raw), "`")
		if item == "" {
			continue
		}
		idx := strings.Index(item, ":")
		if idx < 0 {
			return nil, fmt.Errorf("Ожидался формат «репозиторий:SHA» в «Итоговый SHA кода», получено: %s", item)
		}
		name := strings.Trim(strings.TrimSpace(item[:idx]), "`")
		sha := strings.Trim(strings.TrimSpace(item[idx+1:]), "`")
		if _, err := validateRepoName(name, true); err != nil {
			return nil, err
		}
		if !shaRe.MatchString(sha) {
			return nil, fmt.Errorf("Некорректный SHA для «%s»: %s", name, sha)
		}
		if _, dup := result[name]; dup {
			return nil, fmt.Errorf("Дублирующийся репозиторий «%s» в «Итоговый SHA кода».", name)
		}
		result[name] = sha
	}
	if len(result) == 0 {
		return nil, errors.New("Поле «Итоговый SHA кода» должно содержать пары repo:SHA.")
	}
	return result, nil
}

// FormatRepoSHAs formats {repo: sha} in deterministic sorted order.
func FormatRepoSHAs(mapping map[string]string) string {
	names := make([]string, 0, len(mapping))
	for name := range mapping {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + ":" + mapping[name]
	}
	return strings.Join(parts, ", ")
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func resolveClean(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func expandUser(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}
