package installer

import (
	"encoding/json"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"yah/internal/core"
	"yah/internal/guardrails"
)

var (
	conventionalRe               = regexp.MustCompile(core.ConventionalCommitPattern)
	ticketCandidateRe            = regexp.MustCompile(`(?:^|[^A-Za-z0-9])([A-Z]{2,10}-[0-9]{1,7})(?:$|[^A-Za-z0-9])`)
	allowlistedProtectedBranches = []string{"main", "master", "develop", "staging", "production"}
	ticketFalsePositives         = map[string]bool{
		"AES": true, "AMD": true, "API": true, "ARM": true, "AWS": true, "CLI": true,
		"CPU": true, "CSS": true, "CVE": true, "DB": true, "DNS": true, "EC": true,
		"GCP": true, "GPU": true, "HTML": true, "HTTP": true, "HTTPS": true, "ID": true,
		"ISO": true, "JSON": true, "JWT": true, "MD": true, "MR": true, "OS": true,
		"PR": true, "RAM": true, "RC": true, "RFC": true, "RSA": true, "SDK": true,
		"SHA": true, "SQL": true, "SSH": true, "SSL": true, "TCP": true, "TLS": true,
		"UDP": true, "UI": true, "URI": true, "URL": true, "UTF": true, "UUID": true,
		"UX": true, "XML": true, "YAML": true,
	}
)

type repoGitInfo struct {
	isGit                bool
	defaultBranch        string
	protectedBranches    []string
	remote               string
	hasRemote            bool
	provider             string
	syncStrategy         string
	mergeStrategy        string
	conventional         bool
	conventionalExplicit bool
	hasTicketPattern     bool
	ticketInBranch       bool
	ticketInCommit       bool
	branchPrefix         string
	branchPreset         string
	signals              []string
}

func detectGitPolicy(root string, isWS bool, servicePaths []string, connectors []string) (*detectedGit, []string) {
	rootInfo := inspectRepoGit(root)
	var allInfos []repoGitInfo
	if rootInfo.isGit {
		allInfos = append(allInfos, rootInfo)
	}
	if isWS {
		for _, sp := range servicePaths {
			if info := inspectRepoGit(sp); info.isGit {
				allInfos = append(allInfos, info)
			}
		}
	}
	if len(allInfos) == 0 {
		return nil, nil
	}

	var signals []string
	addSig := func(s string) {
		if s != "" && !slices.Contains(signals, s) {
			signals = append(signals, s)
		}
	}

	g := &detectedGit{
		SyncStrategy:    "merge",
		MergeStrategy:   "no-ff",
		FinishMode:      "local-merge",
		PushPolicy:      "deny",
		CommitArtifacts: "local-only",
	}

	// Default branch: single source of truth in .yah.json for both single-repo and multi-repo.
	if rootInfo.defaultBranch != "" {
		g.DefaultBranch = rootInfo.defaultBranch
	} else {
		for _, info := range allInfos {
			if info.defaultBranch != "" {
				g.DefaultBranch = info.defaultBranch
				break
			}
		}
		if g.DefaultBranch == "" {
			g.DefaultBranch = "main"
		}
	}

	// Remote & fetch_before_branch.
	hasRemote := false
	remote := ""
	for _, info := range allInfos {
		if info.hasRemote {
			hasRemote = true
			if info.remote == "origin" {
				remote = "origin"
				break
			}
			if remote == "" {
				remote = info.remote
			}
		}
	}
	if remote != "" {
		g.Remote = remote
	} else {
		g.Remote = "origin"
	}
	fetchVal := hasRemote
	g.FetchBeforeBranch = &fetchVal
	if !hasRemote {
		addSig("git.fetch_before_branch: false (no remote configured)")
	}

	// Protected branches (allowlisted long-lived branches distinct from default_branch).
	protSet := map[string]bool{}
	for _, info := range allInfos {
		for _, b := range info.protectedBranches {
			if b == g.DefaultBranch {
				continue
			}
			protSet[b] = true
		}
	}
	for b := range protSet {
		g.ProtectedBranches = append(g.ProtectedBranches, b)
	}
	sort.Strings(g.ProtectedBranches)

	// Sync & merge strategy.
	for _, info := range allInfos {
		if info.syncStrategy == "rebase" {
			g.SyncStrategy = "rebase"
			addSig("git.sync_strategy: rebase (.git/config pull.rebase)")
			break
		}
	}
	for _, info := range allInfos {
		if info.mergeStrategy == "ff-only" {
			g.MergeStrategy = "ff-only"
			addSig("git.merge_strategy: ff-only (.git/config merge.ff)")
			break
		}
	}

	// Provider (github / gitlab) & matching project connector.
	providers := map[string]bool{}
	for _, info := range allInfos {
		if info.provider != "" {
			providers[info.provider] = true
		}
	}
	if len(providers) == 1 {
		for p := range providers {
			pr := &detectedPR{Provider: p}
			for _, conn := range connectors {
				if strings.EqualFold(conn, p) || strings.Contains(strings.ToLower(conn), p) {
					pr.Connector = conn
					break
				}
			}
			g.PR = pr
			addSig("git.pr.provider: " + p)
		}
	}

	// Conventional commits.
	convVotes := 0
	convExplicit := false
	for _, info := range allInfos {
		if info.conventionalExplicit {
			convExplicit = true
		}
		if info.conventional {
			convVotes++
		}
	}
	if convExplicit || (convVotes > 0 && convVotes*2 >= len(allInfos)) {
		g.CommitPreset = "conventional"
		addSig("git.commit_preset: conventional")
	}

	// Ticket pattern & branch template.
	prefixCounts := map[string]int{}
	ticketDetected := false
	ticketBranch := false
	ticketCommit := false
	for _, info := range allInfos {
		if info.branchPrefix != "" {
			prefixCounts[info.branchPrefix]++
		}
		if info.hasTicketPattern {
			ticketDetected = true
		}
		if info.ticketInBranch {
			ticketBranch = true
		}
		if info.ticketInCommit {
			ticketCommit = true
		}
	}
	prefix := "feature/"
	bestCount := 0
	for _, cand := range []string{"feature/", "feat/", "task/"} {
		if prefixCounts[cand] > bestCount {
			bestCount = prefixCounts[cand]
			prefix = cand
		}
	}
	if ticketDetected {
		g.TicketPattern = "[A-Z]+-[0-9]+"
		g.RequireTicketInBranch = ticketBranch
		g.RequireTicketInCommit = ticketCommit
		addSig("git.ticket_pattern: [A-Z]+-[0-9]+")
	}
	if ticketBranch {
		g.BranchTemplate = prefix + "{ticket}-{slug}"
	} else {
		g.BranchTemplate = prefix + "{slug}"
	}

	// Synthesize safe commit_example when commit rules are detected.
	switch {
	case g.CommitPreset == "conventional" && g.RequireTicketInCommit:
		g.CommitExample = "feat(scope): [PROJ-123] short description"
	case g.CommitPreset == "conventional":
		g.CommitExample = "feat(scope): short description"
	case g.RequireTicketInCommit:
		g.CommitExample = "[PROJ-123] short description"
	}

	for _, sig := range rootInfo.signals {
		addSig(sig)
	}
	preset := rootInfo.branchPreset
	if preset == "" {
		presetCounts := map[string]int{}
		for _, info := range allInfos {
			if info.branchPreset != "" {
				presetCounts[info.branchPreset]++
			}
		}
		bestPresetCount := 0
		for _, cand := range []string{"gitflow", "release", "env"} {
			if presetCounts[cand] > bestPresetCount {
				bestPresetCount = presetCounts[cand]
				preset = cand
			}
		}
	}
	if preset != "" {
		g.RecommendedPreset = preset
		addSig("Рекомендуемая схема веток: " + preset + " (настраивается в интерактивном `yah install` / `yah sync` или через `git.branches` в .yah.json)")
	} else {
		g.RecommendedPreset = "trunk"
	}
	return g, signals
}

func inspectRepoGit(root string) repoGitInfo {
	var info repoGitInfo
	gitDir, commonDir, ok := guardrails.ResolveGitDirsNoGit(root)
	if !ok {
		return info
	}
	info.isGit = true

	// 1. Parse <commonDir>/config (INI, pure Go, never leak URLs).
	remotes, remoteProviders, syncStrat, mergeStrat := parseGitConfigNoGit(filepath.Join(commonDir, "config"))
	if len(remotes) > 0 {
		info.hasRemote = true
		if slices.Contains(remotes, "origin") {
			info.remote = "origin"
		} else {
			info.remote = remotes[0]
		}
		if p := remoteProviders[info.remote]; p != "" {
			info.provider = p
		}
	}
	if info.provider == "" {
		if fileExists(filepath.Join(root, ".gitlab-ci.yml")) || dirExists(filepath.Join(root, ".gitlab")) {
			info.provider = "gitlab"
		} else if dirExists(filepath.Join(root, ".github")) {
			info.provider = "github"
		}
	}
	info.syncStrategy = syncStrat
	info.mergeStrategy = mergeStrat

	// 2. Collect local & remote refs + packed-refs without spawning git.
	localRefs, remoteRefs, remoteHeadBranch := readGitRefsNoGit(commonDir, info.remote)
	headBranch := readGitHeadBranch(gitDir)

	// 3. Determine default_branch.
	switch {
	case remoteHeadBranch != "" && isSafeBranchName(remoteHeadBranch):
		info.defaultBranch = remoteHeadBranch
		info.signals = append(info.signals, "git.default_branch: "+remoteHeadBranch+" (remote HEAD)")
	case slices.Contains(localRefs, "main") || slices.Contains(remoteRefs, "main"):
		info.defaultBranch = "main"
	case slices.Contains(localRefs, "master") || slices.Contains(remoteRefs, "master"):
		info.defaultBranch = "master"
	case slices.Contains(localRefs, "develop") || slices.Contains(remoteRefs, "develop"):
		info.defaultBranch = "develop"
	case slices.Contains(localRefs, "trunk") || slices.Contains(remoteRefs, "trunk"):
		info.defaultBranch = "trunk"
	case isStandardBranch(headBranch):
		info.defaultBranch = headBranch
	case len(localRefs) == 1 && isSafeBranchName(localRefs[0]):
		info.defaultBranch = localRefs[0]
	case isSafeBranchName(headBranch):
		info.defaultBranch = headBranch
	default:
		if ciBranch := detectCIBranch(root); ciBranch != "" {
			info.defaultBranch = ciBranch
		}
	}

	// 4. Protected branches (allowlisted standard names + release/*).
	allRefs := append(append([]string(nil), localRefs...), remoteRefs...)
	protSet := map[string]bool{}
	for _, ref := range allRefs {
		if slices.Contains(allowlistedProtectedBranches, ref) && ref != info.defaultBranch {
			protSet[ref] = true
		}
		if strings.HasPrefix(ref, "release/") {
			protSet["release/*"] = true
		}
	}
	switch {
	case protSet["release/*"] && slices.Contains(allRefs, "develop"):
		info.branchPreset = "gitflow"
	case protSet["release/*"]:
		info.branchPreset = "release"
	case slices.Contains(allRefs, "dev") && slices.Contains(allRefs, "stage"):
		info.branchPreset = "env"
	}
	for _, ciProt := range detectCIProtectedBranches(root) {
		if ciProt != info.defaultBranch {
			protSet[ciProt] = true
		}
	}
	for b := range protSet {
		info.protectedBranches = append(info.protectedBranches, b)
	}
	sort.Strings(info.protectedBranches)

	// 5. Commit convention detection (configs + hooks + statistical reflog check).
	if hasExplicitConventionalConfig(root) {
		info.conventional = true
		info.conventionalExplicit = true
	}

	subjects := readRecentCommitSubjects(gitDir, commonDir)
	if !info.conventional && len(subjects) >= 3 {
		matches := 0
		for _, subj := range subjects {
			if conventionalRe.MatchString(subj) {
				matches++
			}
		}
		if matches*10 >= len(subjects)*6 {
			info.conventional = true
		}
	}

	// 6. Ticket & branch prefix detection (strictly statistical / allowlisted output).
	prefixCounts := map[string]int{}
	featureBranches := 0
	ticketBranches := 0
	seenRef := map[string]bool{}
	for _, ref := range allRefs {
		if seenRef[ref] {
			continue
		}
		seenRef[ref] = true
		if ref == info.defaultBranch || slices.Contains(allowlistedProtectedBranches, ref) {
			continue
		}
		featureBranches++
		for _, pref := range []string{"feature/", "feat/", "task/"} {
			if strings.HasPrefix(ref, pref) {
				prefixCounts[pref]++
				break
			}
		}
		if containsTicketKey(ref) {
			ticketBranches++
		}
	}
	bestPref := ""
	bestCnt := 0
	for _, pref := range []string{"feature/", "feat/", "task/"} {
		if prefixCounts[pref] > bestCnt {
			bestCnt = prefixCounts[pref]
			bestPref = pref
		}
	}
	info.branchPrefix = bestPref

	if ticketBranches >= 2 && ticketBranches*2 >= featureBranches {
		info.hasTicketPattern = true
		info.ticketInBranch = true
	}
	if len(subjects) >= 3 {
		ticketCommits := 0
		for _, subj := range subjects {
			if containsTicketKey(subj) {
				ticketCommits++
			}
		}
		if ticketCommits*10 >= len(subjects)*6 {
			info.hasTicketPattern = true
			info.ticketInCommit = true
		}
	}
	if !info.hasTicketPattern && hasTicketPRTemplate(root) {
		info.hasTicketPattern = true
	}

	return info
}

func parseGitConfigNoGit(configPath string) (remotes []string, providers map[string]string, syncStrategy, mergeStrategy string) {
	providers = map[string]string{}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, providers, "", ""
	}
	section := ""
	subSection := ""
	for _, rawLine := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			header := strings.TrimSpace(line[1 : len(line)-1])
			section, subSection = parseINISection(header)
			if section == "remote" && safeRemoteNameRe.MatchString(subSection) && !slices.Contains(remotes, subSection) {
				remotes = append(remotes, subSection)
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.Trim(strings.TrimSpace(v), `"'`)
		switch section {
		case "remote":
			if key == "url" && subSection != "" && providers[subSection] == "" {
				if p := classifyGitProviderURL(val); p != "" {
					providers[subSection] = p
				}
			}
		case "pull":
			if key == "rebase" {
				low := strings.ToLower(val)
				if low == "true" || low == "merges" || low == "interactive" || low == "preserve" {
					syncStrategy = "rebase"
				}
			}
		case "merge":
			if key == "ff" && strings.EqualFold(val, "only") {
				mergeStrategy = "ff-only"
			}
		}
	}
	return remotes, providers, syncStrategy, mergeStrategy
}

func parseINISection(header string) (string, string) {
	if idx := strings.IndexAny(header, " \t"); idx >= 0 {
		sec := strings.ToLower(strings.TrimSpace(header[:idx]))
		sub := strings.Trim(strings.TrimSpace(header[idx+1:]), `"`)
		return sec, sub
	}
	return strings.ToLower(header), ""
}

// classifyGitProviderURL inspects only the hostname of a remote URL and returns
// "github", "gitlab", or "". Never returns or logs the URL itself.
func classifyGitProviderURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	host := ""
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			host = strings.ToLower(u.Hostname())
		}
	} else if at := strings.Index(s, "@"); at >= 0 {
		rest := s[at+1:]
		if colon := strings.Index(rest, ":"); colon > 0 {
			host = strings.ToLower(rest[:colon])
		}
	}
	if host == "" {
		return ""
	}
	switch {
	case host == "github.com" || strings.HasSuffix(host, ".github.com") || strings.Contains(host, "github"):
		return "github"
	case host == "gitlab.com" || strings.HasSuffix(host, ".gitlab.com") || strings.Contains(host, "gitlab"):
		return "gitlab"
	}
	return ""
}

func readGitHeadBranch(gitDir string) string {
	data, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(data))
	if strings.HasPrefix(line, "ref: refs/heads/") {
		return strings.TrimPrefix(line, "ref: refs/heads/")
	}
	return ""
}

func readGitRefsNoGit(commonDir, remote string) (localRefs, remoteRefs []string, remoteHead string) {
	if remote == "" {
		remote = "origin"
	}
	walkRefs := func(baseDir string, dst *[]string) {
		if !dirExists(baseDir) {
			return
		}
		_ = filepath.WalkDir(baseDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(baseDir, p)
			if err != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			if rel == "HEAD" {
				return nil
			}
			if !slices.Contains(*dst, rel) {
				*dst = append(*dst, rel)
			}
			return nil
		})
	}
	walkRefs(filepath.Join(commonDir, "refs", "heads"), &localRefs)
	walkRefs(filepath.Join(commonDir, "refs", "remotes", remote), &remoteRefs)

	if data, err := os.ReadFile(filepath.Join(commonDir, "refs", "remotes", remote, "HEAD")); err == nil {
		line := strings.TrimSpace(string(data))
		prefix := "ref: refs/remotes/" + remote + "/"
		if strings.HasPrefix(line, prefix) {
			remoteHead = strings.TrimPrefix(line, prefix)
		}
	}

	if data, err := os.ReadFile(filepath.Join(commonDir, "packed-refs")); err == nil {
		headPrefix := "refs/heads/"
		remPrefix := "refs/remotes/" + remote + "/"
		for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "^") {
				continue
			}
			parts := strings.Fields(trimmed)
			if len(parts) < 2 {
				continue
			}
			ref := parts[1]
			if strings.HasPrefix(ref, headPrefix) {
				name := strings.TrimPrefix(ref, headPrefix)
				if !slices.Contains(localRefs, name) {
					localRefs = append(localRefs, name)
				}
			} else if strings.HasPrefix(ref, remPrefix) {
				name := strings.TrimPrefix(ref, remPrefix)
				if name != "HEAD" && !slices.Contains(remoteRefs, name) {
					remoteRefs = append(remoteRefs, name)
				}
			}
		}
	}
	sort.Strings(localRefs)
	sort.Strings(remoteRefs)
	return localRefs, remoteRefs, remoteHead
}

func readRecentCommitSubjects(gitDir, commonDir string) []string {
	var subjects []string
	paths := []string{filepath.Join(gitDir, "logs", "HEAD")}
	if commonDir != gitDir {
		paths = append(paths, filepath.Join(commonDir, "logs", "HEAD"))
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		for i := len(lines) - 1; i >= 0 && len(subjects) < maxGitLogEntries; i-- {
			_, msg, ok := strings.Cut(lines[i], "\t")
			if !ok {
				continue
			}
			var subj string
			switch {
			case strings.HasPrefix(msg, "commit: "):
				subj = strings.TrimPrefix(msg, "commit: ")
			case strings.HasPrefix(msg, "commit (initial): "):
				subj = strings.TrimPrefix(msg, "commit (initial): ")
			case strings.HasPrefix(msg, "commit (amend): "):
				subj = strings.TrimPrefix(msg, "commit (amend): ")
			default:
				continue
			}
			subj = strings.TrimSpace(subj)
			if subj == "" || strings.HasPrefix(subj, "Merge ") {
				continue
			}
			subjects = append(subjects, subj)
		}
		if len(subjects) > 0 {
			break
		}
	}
	return subjects
}

func hasExplicitConventionalConfig(root string) bool {
	markers := []string{
		"commitlint.config.js", "commitlint.config.cjs", "commitlint.config.mjs", "commitlint.config.ts",
		".commitlintrc", ".commitlintrc.json", ".commitlintrc.yaml", ".commitlintrc.yml", ".commitlintrc.js", ".commitlintrc.cjs",
		".releaserc", ".releaserc.json", ".releaserc.yaml", ".releaserc.yml", ".releaserc.js",
		"release.config.js", "release.config.cjs", "release-please-config.json", ".release-please-manifest.json",
		"cliff.toml", ".czrc", ".cz.json", ".cz.toml",
	}
	for _, m := range markers {
		if fileExists(filepath.Join(root, m)) {
			return true
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "package.json")); err == nil {
		var pkg map[string]any
		if json.Unmarshal(data, &pkg) == nil && pkg != nil {
			if _, ok := pkg["commitlint"]; ok {
				return true
			}
			for _, dep := range []string{
				"@commitlint/cli", "@commitlint/config-conventional",
				"conventional-changelog", "cz-conventional-changelog",
				"semantic-release", "standard-version", "commitizen",
			} {
				if pkgHasDep(pkg, dep) {
					return true
				}
			}
		}
	}
	for _, hookFile := range []string{
		".husky/commit-msg", ".githooks/commit-msg", ".pre-commit-config.yaml", "lefthook.yml", ".lefthook.yml",
	} {
		if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(hookFile))); err == nil {
			low := strings.ToLower(string(data))
			for _, token := range []string{"commitlint", "conventional-pre-commit", "conventionalcommits", "cz check", "cog check"} {
				if strings.Contains(low, token) {
					return true
				}
			}
		}
	}
	return false
}

func containsTicketKey(text string) bool {
	for _, m := range ticketCandidateRe.FindAllStringSubmatch(text, -1) {
		if len(m) < 2 {
			continue
		}
		prefix, _, _ := strings.Cut(m[1], "-")
		if !ticketFalsePositives[prefix] {
			return true
		}
	}
	return false
}

func hasTicketPRTemplate(root string) bool {
	candidates := []string{
		".github/pull_request_template.md",
		".github/PULL_REQUEST_TEMPLATE.md",
		".gitlab/merge_request_templates/Default.md",
	}
	for _, rel := range candidates {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		text := string(data)
		if strings.Contains(text, "[A-Z]+-[0-9]+") || strings.Contains(text, "PROJ-123") || strings.Contains(text, "JIRA-") {
			return true
		}
	}
	return false
}

func detectCIBranch(root string) string {
	for _, b := range detectCIProtectedBranches(root) {
		if b == "main" || b == "master" || b == "develop" {
			return b
		}
	}
	return ""
}

func detectCIProtectedBranches(root string) []string {
	var found []string
	add := func(b string) {
		if !slices.Contains(found, b) {
			found = append(found, b)
		}
	}
	scanText := func(text string) {
		low := strings.ToLower(text)
		for _, b := range allowlistedProtectedBranches {
			if strings.Contains(low, "["+b) || strings.Contains(low, "- "+b+"\n") || strings.Contains(low, "'"+b+"'") || strings.Contains(low, `"`+b+`"`) {
				add(b)
			}
		}
		if strings.Contains(low, "release/") || strings.Contains(low, "release/*") {
			add("release/*")
		}
	}
	if matches, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.y*ml")); err == nil {
		for _, m := range matches {
			if data, err := os.ReadFile(m); err == nil {
				scanText(string(data))
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, ".gitlab-ci.yml")); err == nil {
		scanText(string(data))
	}
	sort.Strings(found)
	return found
}

// DetectHookCandidates finds existing hook/schema/linter configs in target that can be wired
// into project .yah.json hooks.
func DetectHookCandidates(target string) []HookCandidate {
	return detectHookCandidates(target, "")
}

func detectHookCandidates(target, source string) []HookCandidate {
	var out []HookCandidate
	seen := map[string]bool{}
	add := func(src, event, reason string) {
		key := src + "|" + event
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, HookCandidate{
			Source:         src,
			SuggestedEvent: event,
			Reason:         reason,
		})
	}
	roots := []string{target}
	if source != "" && source != target {
		roots = append(roots, source)
	}
	for _, root := range roots {
		for _, f := range []struct {
			rel    string
			event  string
			reason string
		}{
			{".husky/pre-commit", "validate_done", "существующий pre-commit хук Husky — часть проверок можно продублировать в validate_done"},
			{".husky/commit-msg", "validate_done", "проверка формата коммитов Husky (также см. git.commit_preset / git.commit_pattern)"},
			{".pre-commit-config.yaml", "validate_done", "правила pre-commit — быстрые линтеры/проверки можно подключить к validate_done"},
			{"lefthook.yml", "validate_done", "правила lefthook — быстрые проверки можно подключить к validate_done"},
			{".lefthook.yml", "validate_done", "правила lefthook — быстрые проверки можно подключить к validate_done"},
			{".claude/settings.json", "before_transition", "хуки Claude Code — перенести ограничения в проектные hooks yah"},
			{".cursor/hooks.json", "before_transition", "хуки Cursor — перенести ограничения в проектные hooks yah"},
			{"openapi.yaml", "validate_done", "OpenAPI-спецификация — можно проверять валидность/breaking changes при правке API"},
			{"openapi.yml", "validate_done", "OpenAPI-спецификация — можно проверять валидность/breaking changes при правке API"},
			{"api/openapi.yaml", "validate_done", "OpenAPI-спецификация — можно проверять валидность/breaking changes при правке API"},
			{"buf.yaml", "validate_done", "Protobuf/Buf — можно запускать buf lint / breaking check в validate_done"},
			{"prisma/schema.prisma", "validate_done", "Prisma schema — можно валидировать схему при изменениях БД"},
		} {
			if fileExists(filepath.Join(root, filepath.FromSlash(f.rel))) {
				add(f.rel, f.event, f.reason)
			}
		}
		if dirExists(filepath.Join(root, ".opencode", "plugins")) {
			add(".opencode/plugins", "prompt_dynamic", "плагины OpenCode — перенести ролевой контекст/ограничения в hooks yah")
		}
	}
	return out
}

func isStandardBranch(name string) bool {
	switch name {
	case "main", "master", "develop", "trunk":
		return true
	}
	return false
}
