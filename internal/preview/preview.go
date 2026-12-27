package preview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

const DefaultReadyTimeout = 30

var (
	urlRe       = regexp.MustCompile(`https?://(?:localhost|127\.0\.0\.1|0\.0\.0\.0|\[::1\]):\d+(?:/[^\s"'<>]*)?`)
	safeLabelRe = regexp.MustCompile(`[^a-z0-9._-]+`)
)

type previewState struct {
	Services map[string]*serviceEntry `json:"services"`
}

type serviceEntry struct {
	PID                  int    `json:"pid"`
	PGID                 int    `json:"pgid"`
	Port                 int    `json:"port"`
	URL                  string `json:"url"`
	Command              string `json:"command"`
	Cwd                  string `json:"cwd"`
	Log                  string `json:"log"`
	SymlinkedNodeModules bool   `json:"symlinked_node_modules"`
	BrowserPageID        string `json:"browser_page_id,omitempty"`
}

func resolveGitDir(root string) string {
	dotGit := filepath.Join(root, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return ""
	}
	if info.IsDir() {
		if r, err := filepath.EvalSymlinks(dotGit); err == nil {
			return r
		}
		return dotGit
	}
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(string(data))
	if !strings.HasPrefix(text, "gitdir:") {
		return ""
	}
	target := strings.TrimSpace(strings.TrimPrefix(text, "gitdir:"))
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	if st, err := os.Stat(target); err == nil && st.IsDir() {
		if r, err := filepath.EvalSymlinks(target); err == nil {
			return r
		}
		return target
	}
	return ""
}

func stateFile(root, slug string) (string, error) {
	gd := resolveGitDir(root)
	if gd == "" {
		return "", fmt.Errorf("Не удалось определить git-каталог для %s.", root)
	}
	return filepath.Join(gd, fmt.Sprintf("agent-flow-preview-%s.json", slug)), nil
}

func logFile(root, slug, label string) (string, error) {
	sf, err := stateFile(root, slug)
	if err != nil {
		return "", err
	}
	safe := strings.Trim(safeLabelRe.ReplaceAllString(strings.ToLower(label), "-"), "-")
	if safe == "" {
		safe = "app"
	}
	return filepath.Join(filepath.Dir(sf), fmt.Sprintf("agent-flow-preview-%s-%s.log", slug, safe)), nil
}

func loadState(root, slug string) previewState {
	sf, err := stateFile(root, slug)
	if err != nil {
		return previewState{Services: map[string]*serviceEntry{}}
	}
	data, err := os.ReadFile(sf)
	if err != nil {
		return previewState{Services: map[string]*serviceEntry{}}
	}
	var st previewState
	if json.Unmarshal(data, &st) != nil || st.Services == nil {
		return previewState{Services: map[string]*serviceEntry{}}
	}
	return st
}

func saveState(root, slug string, st previewState) error {
	sf, err := stateFile(root, slug)
	if err != nil {
		return err
	}
	if len(st.Services) == 0 {
		_ = os.Remove(sf)
		return nil
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return core.WriteFileAtomic(sf, data, 0o600)
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}

func pickFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func normalizeURL(raw string) string {
	s := strings.ReplaceAll(raw, "://0.0.0.0:", "://127.0.0.1:")
	s = strings.ReplaceAll(s, "://[::1]:", "://127.0.0.1:")
	return strings.TrimRight(s, ".,;)")
}

func urlResponds(rawURL string) bool {
	client := &http.Client{Timeout: time.Second}
	resp, err := client.Get(rawURL)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode < 600
}

func detectPackageManager(repoPath string) string {
	if isFile(filepath.Join(repoPath, "pnpm-lock.yaml")) {
		return "pnpm"
	}
	if isFile(filepath.Join(repoPath, "yarn.lock")) {
		return "yarn"
	}
	if isFile(filepath.Join(repoPath, "bun.lockb")) || isFile(filepath.Join(repoPath, "bun.lock")) {
		return "bun"
	}
	return "npm"
}

type previewConfig struct {
	Command      string
	URL          string
	ReadyTimeout int
}

func loadServicePreviewConfig(repoPath string, wsEntry *workspace.RepoEntry) previewConfig {
	var cfg previewConfig
	if wsEntry != nil {
		cfg.Command = wsEntry.PreviewCommand
		cfg.URL = wsEntry.PreviewURL
		cfg.ReadyTimeout = wsEntry.PreviewReadyTimeout
	}
	for _, rel := range []string{".agent-flow.json", filepath.Join("docs", "agent-workflow", "config.json")} {
		p := filepath.Join(repoPath, rel)
		if data, err := os.ReadFile(p); err == nil {
			var loaded map[string]any
			if json.Unmarshal(data, &loaded) == nil && loaded != nil {
				if v, ok := loaded["preview_command"].(string); ok && v != "" {
					cfg.Command = v
				}
				if v, ok := loaded["preview_url"].(string); ok && v != "" {
					cfg.URL = v
				}
				if f, ok := loaded["preview_ready_timeout"].(float64); ok && int(f) > 0 {
					cfg.ReadyTimeout = int(f)
				}
			}
			break
		}
	}
	return cfg
}

// ResolvePreviewCommand returns (command, defaultURL, readyTimeout) for launching a local preview server.
func ResolvePreviewCommand(repoPath string, port int, wsEntry *workspace.RepoEntry) (string, string, int, error) {
	cfg := loadServicePreviewConfig(repoPath, wsEntry)
	timeout := cfg.ReadyTimeout
	if timeout <= 0 {
		timeout = DefaultReadyTimeout
	}
	portStr := strconv.Itoa(port)
	defaultURL := cfg.URL
	if defaultURL == "" {
		defaultURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	defaultURL = strings.ReplaceAll(defaultURL, "{port}", portStr)

	if strings.TrimSpace(cfg.Command) != "" {
		return strings.ReplaceAll(strings.TrimSpace(cfg.Command), "{port}", portStr), defaultURL, timeout, nil
	}

	pkgFile := filepath.Join(repoPath, "package.json")
	if data, err := os.ReadFile(pkgFile); err == nil {
		var pkg map[string]any
		if json.Unmarshal(data, &pkg) == nil && pkg != nil {
			if scripts, ok := pkg["scripts"].(map[string]any); ok {
				pm := detectPackageManager(repoPath)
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
					viteMatches, _ := filepath.Glob(filepath.Join(repoPath, "vite.config.*"))
					if strings.Contains(low, "vite") || len(viteMatches) > 0 {
						return fmt.Sprintf("%s run %s%s--port %d --host 127.0.0.1 --strictPort", pm, scriptName, sep, port), defaultURL, timeout, nil
					}
					if strings.Contains(low, "next ") || strings.HasPrefix(low, "next") {
						return fmt.Sprintf("%s run %s%s-p %d -H 127.0.0.1", pm, scriptName, sep, port), defaultURL, timeout, nil
					}
					if strings.Contains(low, "astro") || strings.Contains(low, "nuxt") {
						return fmt.Sprintf("%s run %s%s--port %d --host 127.0.0.1", pm, scriptName, sep, port), defaultURL, timeout, nil
					}
					return fmt.Sprintf("%s run %s", pm, scriptName), defaultURL, timeout, nil
				}
			}
		}
	}

	// Zero-Python static HTML fallback using our own binary's `preview serve` subcommand!
	for _, htmlCand := range []string{"index.html", "public/index.html", "dist/index.html"} {
		full := filepath.Join(repoPath, htmlCand)
		if isFile(full) {
			serveDir := filepath.Dir(full)
			exe, err := os.Executable()
			if err != nil || exe == "" {
				exe = "agent-flow"
			}
			cmd := fmt.Sprintf("%s preview serve --port %d --dir %s", core.ShellQuote(exe), port, core.ShellQuote(serveDir))
			return cmd, defaultURL, timeout, nil
		}
	}

	return "", "", 0, fmt.Errorf(
		"Не удалось автоматически определить команду запуска превью в %s. Укажи preview_command в .agent-flow.json (например, {\"preview_command\": \"npm run dev -- --port {port}\"}).",
		repoPath,
	)
}

// ServeStatic runs a lightweight built-in HTTP static file server on 127.0.0.1:<port>.
func ServeStatic(dir string, port int) error {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	fmt.Printf("Serving %s on http://%s\n", dir, addr)
	return http.ListenAndServe(addr, http.FileServer(http.Dir(dir)))
}

type previewTarget struct {
	name     string
	cwd      string
	mainPath string
	wsEntry  *workspace.RepoEntry
}

func resolveTargets(ctx context.Context, git core.GitRunner, root string, state *core.FlowState, service string) ([]previewTarget, error) {
	resolvedRoot := resolveClean(root)
	if workspace.IsWorkspace(resolvedRoot) {
		cfg, err := workspace.LoadConfig(ctx, git, resolvedRoot)
		if err != nil {
			return nil, err
		}
		var candidates []string
		if service != "" {
			if _, ok := cfg.Repos[service]; !ok {
				return nil, fmt.Errorf("Сервис «%s» не найден в workspace.json.", service)
			}
			candidates = []string{service}
		} else if state != nil && len(state.Repos) > 0 {
			for name := range state.Repos {
				if name != workspace.WorkspaceRepoName {
					if _, ok := cfg.Repos[name]; ok {
						candidates = append(candidates, name)
					}
				}
			}
			sort.Strings(candidates)
		} else {
			for name := range cfg.Repos {
				candidates = append(candidates, name)
			}
			sort.Strings(candidates)
		}

		var targets []previewTarget
		for _, name := range candidates {
			info := cfg.Repos[name]
			wtPath := workspace.RepoWorktreePath(resolvedRoot, cfg, name)
			cwd := wtPath
			if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
				cwd = info.MainPath
			}
			det, err := workspace.DetectRepoKind(cwd, info.Kind)
			if err != nil {
				return nil, err
			}
			if service != "" || det.IsFrontend {
				entryCopy := info
				targets = append(targets, previewTarget{
					name:     name,
					cwd:      cwd,
					mainPath: info.MainPath,
					wsEntry:  &entryCopy,
				})
			}
		}
		if len(targets) == 0 {
			return nil, errors.New("Среди затронутых репозиториев не найдено фронтовых сервисов. Укажи имя сервиса явно (`FLOW preview <service>`) или задай `--kind frontend`.")
		}
		return targets, nil
	}

	mainPath, _ := workspace.MainCheckout(ctx, git, resolvedRoot)
	name := service
	if name == "" {
		name = filepath.Base(resolvedRoot)
	}
	return []previewTarget{
		{name: name, cwd: resolvedRoot, mainPath: mainPath},
	}, nil
}

func maybeSymlinkNodeModules(cwd, mainPath string) bool {
	if !isFile(filepath.Join(cwd, "package.json")) {
		return false
	}
	wtNM := filepath.Join(cwd, "node_modules")
	mainNM := filepath.Join(mainPath, "node_modules")
	if _, err := os.Lstat(wtNM); err == nil {
		return false
	}
	if resolveClean(cwd) == resolveClean(mainPath) {
		return false
	}
	if info, err := os.Stat(mainNM); err != nil || !info.IsDir() {
		return false
	}
	return os.Symlink(mainNM, wtNM) == nil
}

func openInOrcaBrowser(ctx context.Context, orca core.OrcaClient, root, targetURL, existingPageID string) (bool, string, string) {
	if orca == nil {
		return false, "", "Orca client not configured"
	}
	showRes, err := orca.JSON(ctx, root, "worktree", "show", "--worktree", "path:"+root)
	if err != nil {
		return false, "", err.Error()
	}
	wt, _ := showRes["worktree"].(map[string]any)
	wtID, _ := wt["id"].(string)
	selector := "id:" + wtID
	if existingPageID != "" {
		if _, err := orca.JSON(ctx, root, "browser", "goto", "--page", existingPageID, "--url", targetURL, "--worktree", selector); err == nil {
			return true, existingPageID, ""
		}
	}
	created, err := orca.JSON(ctx, root, "browser", "tab", "create", "--url", targetURL, "--worktree", selector)
	if err != nil {
		return false, "", err.Error()
	}
	var pageID string
	for _, key := range []string{"browserPageId", "pageId", "id"} {
		if v, _ := created[key].(string); v != "" {
			pageID = v
			break
		}
	}
	if pageID == "" {
		if tab, ok := created["tab"].(map[string]any); ok {
			pageID, _ = tab["browserPageId"].(string)
		}
	}
	return true, pageID, ""
}

func stopEntry(entry *serviceEntry) map[string]any {
	if entry == nil {
		return map[string]any{"stopped": false}
	}
	wasRunning := pidAlive(entry.PID)
	pgid := entry.PGID
	if pgid <= 0 {
		pgid = entry.PID
	}
	if wasRunning && pgid > 0 {
		for _, step := range []struct {
			sig  syscall.Signal
			wait time.Duration
		}{
			{syscall.SIGTERM, 2 * time.Second},
			{syscall.SIGKILL, 500 * time.Millisecond},
		} {
			if err := syscall.Kill(-pgid, step.sig); err != nil {
				_ = syscall.Kill(entry.PID, step.sig)
			}
			deadline := time.Now().Add(step.wait)
			for time.Now().Before(deadline) && pidAlive(entry.PID) {
				time.Sleep(50 * time.Millisecond)
			}
			if !pidAlive(entry.PID) {
				break
			}
		}
	}
	removedSymlink := false
	if entry.SymlinkedNodeModules && entry.Cwd != "" {
		nm := filepath.Join(entry.Cwd, "node_modules")
		if info, err := os.Lstat(nm); err == nil && info.Mode()&os.ModeSymlink != 0 {
			if os.Remove(nm) == nil {
				removedSymlink = true
			}
		}
	}
	return map[string]any{
		"stopped":         wasRunning,
		"removed_symlink": removedSymlink,
		"url":             entry.URL,
	}
}

// OpenBrowserFunc opens or focuses a preview URL in the host runtime's browser.
type OpenBrowserFunc func(ctx context.Context, root, url, existingPageID string) (opened bool, pageID string, errMsg string)

// Start launches or reuses local preview server(s) and opens them in the host browser.
func Start(ctx context.Context, git core.GitRunner, orca core.OrcaClient, root, slug string, state *core.FlowState, service string, openBrowser bool, openFn ...OpenBrowserFunc) (map[string]any, error) {
	resolvedRoot := resolveClean(root)
	targets, err := resolveTargets(ctx, git, resolvedRoot, state, service)
	if err != nil {
		return nil, err
	}
	var opener OpenBrowserFunc
	if len(openFn) > 0 && openFn[0] != nil {
		opener = openFn[0]
	} else {
		opener = func(c context.Context, r, u, pid string) (bool, string, string) {
			return openInOrcaBrowser(c, orca, r, u, pid)
		}
	}
	st := loadState(resolvedRoot, slug)
	results := map[string]any{}
	var newlyStarted []string
	rollbackStarted := func() {
		for _, name := range newlyStarted {
			if entry, ok := st.Services[name]; ok {
				stopEntry(entry)
				delete(st.Services, name)
			}
		}
	}

	for _, target := range targets {
		cwd := resolveClean(target.cwd)
		if existing, ok := st.Services[target.name]; ok && existing != nil {
			if pidAlive(existing.PID) && existing.URL != "" && urlResponds(existing.URL) {
				opened, pageID, browserErr := false, existing.BrowserPageID, ""
				if openBrowser {
					opened, pageID, browserErr = opener(ctx, resolvedRoot, existing.URL, existing.BrowserPageID)
				}
				if pageID != "" {
					existing.BrowserPageID = pageID
				}
				row := map[string]any{
					"reused":          true,
					"url":             existing.URL,
					"pid":             existing.PID,
					"cwd":             cwd,
					"command":         existing.Command,
					"browser_opened":  opened,
					"browser_page_id": pageID,
				}
				if browserErr != "" {
					row["browser_error"] = browserErr
				}
				results[target.name] = row
				continue
			}
			stopEntry(existing)
			delete(st.Services, target.name)
		}

		port, err := pickFreePort()
		if err != nil {
			rollbackStarted()
			return nil, err
		}
		cmdStr, defaultURL, timeout, err := ResolvePreviewCommand(cwd, port, target.wsEntry)
		if err != nil {
			rollbackStarted()
			return nil, err
		}
		symlinked := maybeSymlinkNodeModules(cwd, target.mainPath)
		logPath, err := logFile(resolvedRoot, slug, target.name)
		if err != nil {
			rollbackStarted()
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
			rollbackStarted()
			return nil, err
		}
		logFH, err := os.Create(logPath)
		if err != nil {
			if symlinked {
				_ = os.Remove(filepath.Join(cwd, "node_modules"))
			}
			rollbackStarted()
			return nil, err
		}

		cmd := exec.Command("sh", "-c", cmdStr)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), fmt.Sprintf("PORT=%d", port), "HOST=127.0.0.1", "BROWSER=none")
		cmd.Stdout = logFH
		cmd.Stderr = logFH
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			_ = logFH.Close()
			if symlinked {
				_ = os.Remove(filepath.Join(cwd, "node_modules"))
			}
			rollbackStarted()
			return nil, err
		}
		pid := cmd.Process.Pid
		exited := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(exited)
		}()

		detectedURL := defaultURL
		ready := false
		waitSecs := timeout
		if waitSecs < 2 {
			waitSecs = 2
		}
		deadline := time.Now().Add(time.Duration(waitSecs) * time.Second)
		for time.Now().Before(deadline) {
			select {
			case <-exited:
				goto doneWait
			default:
			}
			if logBytes, err := os.ReadFile(logPath); err == nil {
				if match := urlRe.FindString(string(logBytes)); match != "" {
					detectedURL = normalizeURL(match)
				}
			}
			if urlResponds(detectedURL) {
				ready = true
				break
			}
			if detectedURL != defaultURL && urlResponds(defaultURL) {
				detectedURL = defaultURL
				ready = true
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	doneWait:
		_ = logFH.Close()

		if !ready {
			tail := ""
			if logBytes, err := os.ReadFile(logPath); err == nil {
				lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
				if len(lines) > 20 {
					lines = lines[len(lines)-20:]
				}
				tail = strings.Join(lines, "\n")
			}
			stopEntry(&serviceEntry{PID: pid, PGID: pid, Cwd: cwd, SymlinkedNodeModules: symlinked})
			rollbackStarted()
			if tail == "" {
				tail = "(пусто)"
			}
			return nil, fmt.Errorf("Превью для «%s» не запустилось за %dс (%s).\nЛог:\n%s", target.name, timeout, cmdStr, tail)
		}

		opened, pageID, browserErr := false, "", ""
		if openBrowser {
			opened, pageID, browserErr = opener(ctx, resolvedRoot, detectedURL, "")
		}
		st.Services[target.name] = &serviceEntry{
			PID:                  pid,
			PGID:                 pid,
			Port:                 port,
			URL:                  detectedURL,
			Command:              cmdStr,
			Cwd:                  cwd,
			Log:                  logPath,
			SymlinkedNodeModules: symlinked,
			BrowserPageID:        pageID,
		}
		newlyStarted = append(newlyStarted, target.name)
		row := map[string]any{
			"reused":                 false,
			"url":                    detectedURL,
			"pid":                    pid,
			"cwd":                    cwd,
			"command":                cmdStr,
			"symlinked_node_modules": symlinked,
			"browser_opened":         opened,
			"browser_page_id":        pageID,
		}
		if browserErr != "" {
			row["browser_error"] = browserErr
		}
		results[target.name] = row
	}

	if err := saveState(resolvedRoot, slug, st); err != nil {
		return nil, err
	}
	return map[string]any{"slug": slug, "previews": results}, nil
}

// Stop terminates running preview server(s) for slug and removes temporary node_modules symlinks.
func Stop(root, slug, service string) map[string]any {
	resolvedRoot := resolveClean(root)
	if resolveGitDir(resolvedRoot) == "" {
		return map[string]any{"slug": slug, "stopped": map[string]any{}}
	}
	st := loadState(resolvedRoot, slug)
	var names []string
	if service != "" {
		names = []string{service}
	} else {
		for k := range st.Services {
			names = append(names, k)
		}
		sort.Strings(names)
	}
	stopped := map[string]any{}
	for _, name := range names {
		if entry, ok := st.Services[name]; ok {
			delete(st.Services, name)
			stopped[name] = stopEntry(entry)
		}
	}
	_ = saveState(resolvedRoot, slug, st)
	return map[string]any{"slug": slug, "stopped": stopped}
}

// StopAll stops every preview tracked in root's git dir.
func StopAll(root string) map[string]any {
	resolvedRoot := resolveClean(root)
	gd := resolveGitDir(resolvedRoot)
	if gd == "" {
		return map[string]any{}
	}
	matches, _ := filepath.Glob(filepath.Join(gd, "agent-flow-preview-*.json"))
	sort.Strings(matches)
	stopped := map[string]any{}
	for _, m := range matches {
		base := filepath.Base(m)
		slug := strings.TrimSuffix(strings.TrimPrefix(base, "agent-flow-preview-"), ".json")
		res := Stop(resolvedRoot, slug, "")
		if sm, ok := res["stopped"].(map[string]any); ok && len(sm) > 0 {
			stopped[slug] = sm
		}
	}
	return stopped
}

// Status returns running previews for slug, pruning dead entries.
func Status(root, slug string) map[string]any {
	resolvedRoot := resolveClean(root)
	if resolveGitDir(resolvedRoot) == "" {
		return map[string]any{}
	}
	st := loadState(resolvedRoot, slug)
	alive := map[string]any{}
	changed := false
	for name, entry := range st.Services {
		if entry != nil && pidAlive(entry.PID) {
			alive[name] = map[string]any{
				"url":             entry.URL,
				"pid":             entry.PID,
				"browser_page_id": entry.BrowserPageID,
			}
		} else {
			stopEntry(entry)
			delete(st.Services, name)
			changed = true
		}
	}
	if changed {
		_ = saveState(resolvedRoot, slug, st)
	}
	return alive
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func resolveClean(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	return abs
}
