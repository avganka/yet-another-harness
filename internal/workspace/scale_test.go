package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func TestLargeWorkspaceLazyMountIndexQueryGrepAndBulkRegister(t *testing.T) {
	base := t.TempDir()
	wsDir := createGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{
		"README.md": "large workspace\n",
	})
	reposParent := filepath.Join(base, "services")
	if err := os.MkdirAll(reposParent, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create 20 repos (> DefaultLargeThreshold=15): 4 frontend + 16 backend across 4 domains.
	const totalRepos = 20
	const frontendRepos = 4
	domains := []string{"checkout", "billing", "catalog", "identity"}

	for i := 0; i < totalRepos; i++ {
		if i < frontendRepos {
			name := fmt.Sprintf("web-%02d", i+1)
			createGitRepo(t, filepath.Join(reposParent, name), "main", map[string]string{
				"package.json":                     fmt.Sprintf(`{"name":%q,"description":"Web storefront app %d","dependencies":{"react":"^19.0.0","tailwindcss":"^4.0.0"}}`, name, i+1),
				"tsconfig.json":                    `{}`,
				"DESIGN.md":                        "# Design System\n",
				"src/api.ts":                       "export const CANCEL_URL = '/api/v2/orders/cancel';\n",
				".agents/skills/fe-local/SKILL.md": "# Local FE skill\n",
			})
		} else {
			name := fmt.Sprintf("svc-%02d", i-frontendRepos+1)
			files := map[string]string{
				"go.mod":    fmt.Sprintf("module example.com/%s\n\ngo 1.24\n", name),
				"README.md": fmt.Sprintf("# %s\nBackend service for domain %s\n", name, domains[i%len(domains)]),
				"main.go":   fmt.Sprintf("package main\nconst svc = %q\n", name),
			}
			if i == frontendRepos || i == frontendRepos+1 {
				files["api/openapi.yaml"] = "openapi: 3.1.0\npaths:\n  /api/v2/orders/cancel: {}\n"
				files["handler.go"] = "package main\n// calls /api/v2/orders/cancel\n"
			}
			if i == frontendRepos+2 {
				files["proto/billing.proto"] = "syntax = \"proto3\";\nmessage Invoice {}\n"
			}
			createGitRepo(t, filepath.Join(reposParent, name), "main", files)
		}
	}

	git := core.NewExecGitRunner()
	ctx := context.Background()

	if _, _, _, err := InitWorkspaceFile(wsDir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureGitignore(wsDir); err != nil {
		t.Fatal(err)
	}

	discovered, err := DiscoverGitReposInDir(ctx, git, reposParent)
	if err != nil {
		t.Fatalf("DiscoverGitReposInDir: %v", err)
	}
	if len(discovered) != totalRepos {
		t.Fatalf("expected %d discovered repos, got %d", totalRepos, len(discovered))
	}

	bulkRes, err := AddReposBulk(ctx, git, wsDir, discovered, AddRepoOptions{})
	if err != nil {
		t.Fatalf("AddReposBulk: %v", err)
	}
	if bulkRes["count"] != totalRepos {
		t.Fatalf("expected %d registered, got %v", totalRepos, bulkRes)
	}

	// Enrich workspace.json with domains & depends_on for two repos to test reverse deps & domain filters.
	var raw map[string]any
	cfgBytes, _ := os.ReadFile(ConfigPath(wsDir))
	_ = json.Unmarshal(cfgBytes, &raw)
	reposMap := raw["repos"].(map[string]any)
	reposMap["svc-01"].(map[string]any)["domain"] = "checkout"
	reposMap["svc-02"].(map[string]any)["domain"] = "checkout"
	reposMap["svc-02"].(map[string]any)["depends_on"] = []string{"svc-01"}
	reposMap["web-01"].(map[string]any)["domain"] = "checkout"
	reposMap["web-01"].(map[string]any)["depends_on"] = []string{"svc-01"}
	updatedBytes, _ := json.MarshalIndent(raw, "", "  ")
	_ = os.WriteFile(ConfigPath(wsDir), append(updatedBytes, '\n'), 0o644)

	syncRes, err := SyncWorkspace(ctx, git, wsDir)
	if err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}
	if syncRes["mount_mode"] != "lazy" || syncRes["prompt_mode"] != "compact" || syncRes["sync_service_skills"] != false {
		t.Fatalf("expected auto large-workspace modes (lazy/compact/no-skill-sync), got %v", syncRes)
	}
	// Custom skills inside web-* must NOT be copied into workspace root .agents/skills/.
	if skills := ListServiceSkills(wsDir, "web-01"); len(skills) != 0 {
		t.Fatalf("expected 0 root-synced skills in large workspace, got %v", skills)
	}

	// docs/workspace-services.md must use compact table format.
	docBytes, err := os.ReadFile(filepath.Join(wsDir, ServicesDoc))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(docBytes), "| Сервис | Тип | Стек |") {
		t.Fatalf("expected compact markdown table in workspace-services.md, got:\n%s", string(docBytes))
	}

	// PrepareReadonly in lazy mode must mount 0 repos!
	mounted, err := PrepareReadonly(ctx, git, wsDir, nil)
	if err != nil {
		t.Fatalf("PrepareReadonly lazy: %v", err)
	}
	if len(mounted) != 0 {
		t.Fatalf("expected 0 eagerly mounted repos in lazy mode, got %d", len(mounted))
	}
	if isDir(filepath.Join(wsDir, DefaultReposDir)) {
		t.Fatalf("repos/ dir should not be created by lazy PrepareReadonly")
	}

	// On-demand MountReadonly mounts ONLY requested repos.
	onDemand, err := MountReadonly(ctx, git, wsDir, []string{"svc-03"}, nil)
	if err != nil {
		t.Fatalf("MountReadonly: %v", err)
	}
	if len(onDemand) != 1 || onDemand["svc-03"] == nil {
		t.Fatalf("expected only svc-03 mounted, got %v", onDemand)
	}

	// EnsureFeatureWorktrees mounts ONLY affected (2 repos) and records only the 1 mounted readonly repo.
	reposState, roHeads, err := EnsureFeatureWorktrees(ctx, git, wsDir, "orders-cancel", []string{"svc-01", "web-01"}, "feature/orders-cancel", nil)
	if err != nil {
		t.Fatalf("EnsureFeatureWorktrees: %v", err)
	}
	if len(reposState) != 2 {
		t.Fatalf("expected 2 affected repos, got %d", len(reposState))
	}
	if len(roHeads) != 1 || roHeads["svc-03"] == "" {
		t.Fatalf("expected only mounted svc-03 in roHeads, got %v", roHeads)
	}

	// Index cache hit + FindRepos + InspectRepos --with-deps.
	cfg, err := LoadConfig(ctx, git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := LoadOrBuildIndex(ctx, git, wsDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Repos["svc-01"].Contracts[0] != "api/openapi.yaml" {
		t.Fatalf("expected detected openapi contract for svc-01, got %+v", idx.Repos["svc-01"].Contracts)
	}
	if idx.Repos["svc-03"].Contracts[0] != "proto/billing.proto" {
		t.Fatalf("expected detected proto contract for svc-03, got %+v", idx.Repos["svc-03"].Contracts)
	}
	if len(idx.Repos["web-01"].LocalSkills) != 1 || idx.Repos["web-01"].LocalSkills[0] != "fe-local" {
		t.Fatalf("expected web-01 local skill indexed without root copy, got %+v", idx.Repos["web-01"].LocalSkills)
	}

	found := FindRepos(idx, FindOptions{Domain: "checkout", Kind: "backend"})
	if found.Matched != 2 {
		t.Fatalf("expected 2 checkout backend repos, got %+v", found)
	}
	details, err := InspectRepos(idx, wsDir, cfg, []string{"svc-01"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(details) != 1 || !details[0].Mounted || len(details[0].DependedBy) != 2 {
		t.Fatalf("expected svc-01 mounted with 2 reverse deps (svc-02, web-01), got %+v", details)
	}

	// Parallel live git grep across all 20 repos (both mounted and unmounted MainPath).
	grepCount, err := GrepWorkspace(ctx, git, wsDir, cfg, idx, GrepOptions{
		Pattern:   "/api/v2/orders/cancel",
		CountOnly: true,
	})
	if err != nil {
		t.Fatalf("GrepWorkspace: %v", err)
	}
	// 4 web-* repos + svc-01 + svc-02 = 6 matching repos out of 20.
	if grepCount.ReposScanned != totalRepos || grepCount.ReposMatched != 6 {
		t.Fatalf("expected 6/20 repos matched for /api/v2/orders/cancel, got %+v", grepCount)
	}

	// Cleanup removes only the 3 mounted worktrees (svc-01, svc-03, web-01).
	removed, err := RemoveMountedWorktrees(ctx, git, wsDir, nil, false)
	if err != nil {
		t.Fatalf("RemoveMountedWorktrees: %v", err)
	}
	if len(removed) != 3 {
		t.Fatalf("expected 3 removed worktrees, got %v", removed)
	}
}

func TestScale120ReposLazyAndCachedIndex(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 120-repo scale test in -short mode")
	}
	base := t.TempDir()
	wsDir := createGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{"README.md": "ws\n"})
	reposParent := filepath.Join(base, "repos")
	_ = os.MkdirAll(reposParent, 0o755)

	// Fast parallel synthetic creation of 120 git repos (15 frontend + 105 backend).
	const total = 120
	paths := make([]string, total)
	runPool(total, DefaultWorkerConcurrency, func(i int) {
		var name string
		files := map[string]string{}
		if i < 15 {
			name = fmt.Sprintf("fe-%03d", i+1)
			files["package.json"] = fmt.Sprintf(`{"name":%q,"description":"Frontend %d","dependencies":{"react":"^19.0.0"}}`, name, i+1)
			files["app.tsx"] = "export const endpoint = '/api/v2/checkout';\n"
		} else {
			name = fmt.Sprintf("be-%03d", i-14)
			files["go.mod"] = fmt.Sprintf("module example.com/%s\n", name)
			files["main.go"] = fmt.Sprintf("package main\nconst id = %d\n", i)
			if i == 15 || i == 16 || i == 17 {
				files["handler.go"] = "package main\nconst route = \"/api/v2/checkout\"\n"
			}
		}
		dir := filepath.Join(reposParent, name)
		paths[i] = createGitRepo(t, dir, "main", files)
	})

	git := core.NewExecGitRunner()
	ctx := context.Background()
	_, _, _, _ = InitWorkspaceFile(wsDir, false)
	_, _ = EnsureGitignore(wsDir)

	if _, err := AddReposBulk(ctx, git, wsDir, paths, AddRepoOptions{}); err != nil {
		t.Fatalf("AddReposBulk 120: %v", err)
	}

	// Lazy PrepareReadonly must finish nearly instantaneously and mount 0 worktrees.
	t0 := time.Now()
	mounted, err := PrepareReadonly(ctx, git, wsDir, nil)
	if err != nil {
		t.Fatalf("PrepareReadonly 120: %v", err)
	}
	if len(mounted) != 0 {
		t.Fatalf("expected 0 mounted worktrees in lazy mode, got %d", len(mounted))
	}
	if elapsed := time.Since(t0); elapsed > 2*time.Second {
		t.Fatalf("lazy PrepareReadonly on 120 repos took too long: %v", elapsed)
	}

	// Warm index load + Find + Grep across all 120 repos.
	cfg, err := LoadConfig(ctx, git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	tIdx := time.Now()
	idx, err := LoadOrBuildIndex(ctx, git, wsDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(tIdx); elapsed > 200*time.Millisecond {
		t.Fatalf("cached LoadOrBuildIndex on 120 repos took too long: %v", elapsed)
	}
	if len(idx.Repos) != total {
		t.Fatalf("expected %d indexed repos, got %d", total, len(idx.Repos))
	}

	foundFE := FindRepos(idx, FindOptions{Kind: "frontend", Limit: 50})
	if foundFE.Matched != 15 {
		t.Fatalf("expected 15 frontend repos, got %d", foundFE.Matched)
	}

	grepRes, err := GrepWorkspace(ctx, git, wsDir, cfg, idx, GrepOptions{
		Pattern:   "/api/v2/checkout",
		CountOnly: true,
	})
	if err != nil {
		t.Fatalf("GrepWorkspace 120: %v", err)
	}
	if grepRes.ReposScanned != total || grepRes.ReposMatched != 18 {
		t.Fatalf("expected 18/120 matched repos, got %+v", grepRes)
	}

	// Feature worktrees created ONLY for 3 affected repos.
	reposState, roHeads, err := EnsureFeatureWorktrees(ctx, git, wsDir, "scale-feat", []string{"fe-001", "be-001", "be-002"}, "feature/scale-feat", nil)
	if err != nil {
		t.Fatalf("EnsureFeatureWorktrees 120: %v", err)
	}
	if len(reposState) != 3 || len(roHeads) != 0 {
		t.Fatalf("expected 3 affected and 0 readonly heads, got affected=%d ro=%d", len(reposState), len(roHeads))
	}
	removed, err := RemoveMountedWorktrees(ctx, git, wsDir, nil, false)
	if err != nil {
		t.Fatalf("RemoveMountedWorktrees 120: %v", err)
	}
	if len(removed) != 3 {
		t.Fatalf("expected 3 removed worktrees, got %d", len(removed))
	}
}

func TestDirtyNonMainCheckoutImmuneCleanReadGrepFetchAndMount(t *testing.T) {
	base := t.TempDir()
	wsDir := createGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{
		"README.md": "ws\n",
	})
	svcDir := createGitRepo(t, filepath.Join(base, "svc-orders"), "main", map[string]string{
		"api/openapi.yaml": "openapi: 3.1.0\npaths:\n  /v1/orders: {}\n",
		"handler.go":       "package orders\nconst Route = \"/v1/orders\"\n",
	})

	git := core.NewExecGitRunner()
	ctx := context.Background()

	// Set up bare origin remote and push initial main.
	remoteDir := filepath.Join(base, "origin-orders.git")
	if _, err := git.Run(ctx, base, "init", "--bare", remoteDir); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, svcDir, "remote", "add", "origin", remoteDir); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, svcDir, "push", "-u", "origin", "main"); err != nil {
		t.Fatal(err)
	}

	// Simulate another developer pushing a newer commit to origin/main from a separate clone.
	otherClone := filepath.Join(base, "other-clone")
	if _, err := git.Run(ctx, base, "clone", remoteDir, otherClone); err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, otherClone, "config", "user.name", "Other")
	_, _ = git.Run(ctx, otherClone, "config", "user.email", "other@example.com")
	if err := os.WriteFile(filepath.Join(otherClone, "api/openapi.yaml"),
		[]byte("openapi: 3.1.0\npaths:\n  /v1/orders: {}\n  /v2/orders/refund: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = git.Run(ctx, otherClone, "add", ".")
	_, _ = git.Run(ctx, otherClone, "commit", "-m", "add refund endpoint on upstream main")
	if _, err := git.Run(ctx, otherClone, "push", "origin", "main"); err != nil {
		t.Fatal(err)
	}

	// Now sabotage svc-orders MainPath: switch to a different WIP branch, delete openapi.yaml,
	// and leave dirty untracked + modified files!
	if _, err := git.Run(ctx, svcDir, "checkout", "-b", "wip/broken-experiment"); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(svcDir, "api/openapi.yaml"))
	_ = os.WriteFile(filepath.Join(svcDir, "handler.go"), []byte("package orders\nconst Dirty = \"/dirty/only\"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(svcDir, "untracked.go"), []byte("package orders\nconst Untracked = \"/dirty/only\"\n"), 0o644)
	_, _ = git.Run(ctx, svcDir, "add", "handler.go")
	_, _ = git.Run(ctx, svcDir, "commit", "-m", "wip commit")
	_ = os.WriteFile(filepath.Join(svcDir, "handler.go"), []byte("package orders\nconst Uncommitted = \"/dirty/only\"\n"), 0o644)

	// Register svc-orders in workspace.
	_, _, _, _ = InitWorkspaceFile(wsDir, false)
	_, _ = EnsureGitignore(wsDir)
	if _, err := AddRepo(ctx, git, wsDir, svcDir, AddRepoOptions{DefaultBranch: "main"}); err != nil {
		t.Fatalf("AddRepo: %v", err)
	}
	cfg, err := LoadConfig(ctx, git, wsDir)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := LoadOrBuildIndex(ctx, git, wsDir, cfg)
	if err != nil {
		t.Fatal(err)
	}

	// 1. FetchRepos updates origin/main in parallel WITHOUT touching dirty MainPath!
	fetchRes, err := FetchRepos(ctx, git, cfg, idx, FetchOptions{})
	if err != nil {
		t.Fatalf("FetchRepos: %v", err)
	}
	if fetchRes.Fetched != 1 || fetchRes.Repos[0].CleanRef != "origin/main" {
		t.Fatalf("expected origin/main fetched, got %+v", fetchRes)
	}
	// Verify MainPath is STILL untouched on wip/broken-experiment!
	curBr, _ := git.Run(ctx, svcDir, "branch", "--show-current")
	if curBr != "wip/broken-experiment" {
		t.Fatalf("FetchRepos must not touch MainPath branch, got %q", curBr)
	}

	// 2. GrepWorkspace MUST find /v2/orders/refund from fresh origin/main and MUST NOT match /dirty/only!
	grepFresh, err := GrepWorkspace(ctx, git, wsDir, cfg, idx, GrepOptions{Pattern: "/v2/orders/refund"})
	if err != nil {
		t.Fatalf("GrepWorkspace fresh: %v", err)
	}
	if grepFresh.ReposMatched != 1 || grepFresh.Matches[0].Ref != "origin/main" {
		t.Fatalf("expected match on origin/main, got %+v", grepFresh)
	}
	if strings.Contains(grepFresh.Matches[0].Lines[0], "refs/remotes/") {
		t.Fatalf("ref prefix must be stripped from grep lines, got %q", grepFresh.Matches[0].Lines[0])
	}
	grepDirty, err := GrepWorkspace(ctx, git, wsDir, cfg, idx, GrepOptions{Pattern: "/dirty/only"})
	if err != nil {
		t.Fatalf("GrepWorkspace dirty: %v", err)
	}
	if grepDirty.ReposMatched != 0 {
		t.Fatalf("GrepWorkspace must ignore dirty/wip MainPath, got %+v", grepDirty)
	}

	// 3. ReadRepoFile & ListRepoTree read fresh origin/main cleanly despite deleted file in MainPath!
	readRes, err := ReadRepoFile(ctx, git, wsDir, cfg, ReadFileOptions{
		Repo:    "svc-orders",
		RelPath: "api/openapi.yaml",
	})
	if err != nil {
		t.Fatalf("ReadRepoFile: %v", err)
	}
	if readRes.Ref != "origin/main" || !strings.Contains(readRes.Content, "/v2/orders/refund") {
		t.Fatalf("unexpected ReadRepoFile result: %+v", readRes)
	}

	lsRes, err := ListRepoTree(ctx, git, cfg, ListTreeOptions{Repo: "svc-orders", Recursive: true})
	if err != nil {
		t.Fatalf("ListRepoTree: %v", err)
	}
	if lsRes.Ref != "origin/main" || !strings.Contains(strings.Join(lsRes.Entries, ","), "api/openapi.yaml") {
		t.Fatalf("unexpected ListRepoTree result: %+v", lsRes)
	}

	// 4. EnrichRepoDetails warns about dirty non-main MainPath.
	details, err := InspectRepos(idx, wsDir, cfg, []string{"svc-orders"}, false)
	if err != nil {
		t.Fatal(err)
	}
	EnrichRepoDetails(ctx, git, "origin", details)
	if !details[0].MainDirty || details[0].MainBranch != "wip/broken-experiment" || details[0].CleanRef != "origin/main" {
		t.Fatalf("unexpected enriched detail: %+v", details[0])
	}
	infoText := FormatInfoText(details)
	if !strings.Contains(infoText, "workspace read svc-orders:<path>") {
		t.Fatalf("expected dirty MainPath warning in info text:\n%s", infoText)
	}

	// 5. MountReadonlyWithOptions(--fetch) mounts fresh origin/main without touching dirty MainPath!
	mounted, err := MountReadonlyWithOptions(ctx, git, wsDir, []string{"svc-orders"}, MountOptions{Fetch: true}, nil)
	if err != nil {
		t.Fatalf("MountReadonlyWithOptions: %v", err)
	}
	wtPath := mounted["svc-orders"].(map[string]any)["path"].(string)
	mountedBytes, err := os.ReadFile(filepath.Join(wtPath, "api/openapi.yaml"))
	if err != nil || !strings.Contains(string(mountedBytes), "/v2/orders/refund") {
		t.Fatalf("mounted detached worktree should contain upstream origin/main file: err=%v body=%s", err, string(mountedBytes))
	}
	_, _ = RemoveMountedWorktrees(ctx, git, wsDir, nil, false)

	// 6. Security & edge-case checks from code review:
	// - Leading '-' in --ref must be rejected (no git option injection).
	if _, err := ReadRepoFile(ctx, git, wsDir, cfg, ReadFileOptions{Repo: "svc-orders", RelPath: "handler.go", Ref: "--format=raw"}); err == nil {
		t.Fatalf("expected ReadRepoFile to reject leading '-' ref")
	}
	if _, err := ListRepoTree(ctx, git, cfg, ListTreeOptions{Repo: "svc-orders", Ref: "--full-tree"}); err == nil {
		t.Fatalf("expected ListRepoTree to reject leading '-' ref")
	}
	// - Path traversal in Subdir must return error instead of silently listing root.
	if _, err := ListRepoTree(ctx, git, cfg, ListTreeOptions{Repo: "svc-orders", Subdir: "../etc"}); err == nil {
		t.Fatalf("expected ListRepoTree to reject '../etc' subdir traversal")
	}
	// - Clean detached HEAD in MainPath must still trigger warning in EnrichRepoDetails + FormatInfoText.
	if _, err := git.Run(ctx, svcDir, "checkout", "--force", "--detach", "refs/heads/main"); err != nil {
		t.Fatalf("checkout detach: %v", err)
	}
	if _, err := git.Run(ctx, svcDir, "clean", "-fd"); err != nil {
		t.Fatalf("clean: %v", err)
	}
	detDetails, err := InspectRepos(idx, wsDir, cfg, []string{"svc-orders"}, false)
	if err != nil {
		t.Fatal(err)
	}
	EnrichRepoDetails(ctx, git, "origin", detDetails)
	if detDetails[0].MainBranch != "(detached)" || !strings.Contains(FormatInfoText(detDetails), "workspace read svc-orders:<path>") {
		t.Fatalf("expected detached HEAD warning in info output, got %+v\n%s", detDetails[0], FormatInfoText(detDetails))
	}
}

func TestAddReposBulkNameCollisionAndSkillSyncCleanup(t *testing.T) {
	base := t.TempDir()
	wsDir := createGitRepo(t, filepath.Join(base, "ws"), "main", map[string]string{"README.md": "ws\n"})
	repoA := createGitRepo(t, filepath.Join(base, "group-a", "dup"), "main", map[string]string{
		".agents/skills/custom-a/SKILL.md": "# Skill A\n",
	})
	repoB := createGitRepo(t, filepath.Join(base, "group-b", "dup"), "main", map[string]string{
		"main.go": "package main\n",
	})

	git := core.NewExecGitRunner()
	ctx := context.Background()
	_, _, _, _ = InitWorkspaceFile(wsDir, false)
	_, _ = EnsureGitignore(wsDir)

	// Two distinct paths sharing basename "dup" must error instead of silently overwriting.
	if _, err := AddReposBulk(ctx, git, wsDir, []string{repoA, repoB}, AddRepoOptions{}); err == nil || !strings.Contains(err.Error(), "Коллизия имени") {
		t.Fatalf("expected name collision error in AddReposBulk, got %v", err)
	}

	// Register repoA (syncs custom-a skill into root), then set sync_service_skills="never" and sync:
	// previously synced managed skills must be cleaned up!
	if _, err := AddRepo(ctx, git, wsDir, repoA, AddRepoOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := ListServiceSkills(wsDir, "dup"); len(got) != 1 {
		t.Fatalf("expected 1 synced skill before disabling, got %v", got)
	}
	var raw map[string]any
	b, _ := os.ReadFile(ConfigPath(wsDir))
	_ = json.Unmarshal(b, &raw)
	raw["sync_service_skills"] = "never"
	out, _ := json.MarshalIndent(raw, "", "  ")
	_ = os.WriteFile(ConfigPath(wsDir), append(out, '\n'), 0o644)

	if _, err := SyncWorkspace(ctx, git, wsDir); err != nil {
		t.Fatal(err)
	}
	if got := ListServiceSkills(wsDir, "dup"); len(got) != 0 {
		t.Fatalf("expected stale synced skills removed when sync_service_skills=never, got %v", got)
	}
}
