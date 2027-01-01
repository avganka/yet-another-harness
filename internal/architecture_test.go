package internal_test

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const modulePrefix = "yah/"

type packageFile struct {
	pkg     string // e.g. "internal/core"
	relPath string // e.g. "internal/core/git.go"
	imports []string
	astFile *ast.File
}

func scanPackageTree(t *testing.T, rootDir, pkgPrefix string) []packageFile {
	t.Helper()
	root, err := filepath.Abs(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []packageFile
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "files" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		dir := filepath.ToSlash(filepath.Dir(rel))
		if dir == "." {
			return nil
		}
		parsed, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		var imps []string
		for _, imp := range parsed.Imports {
			unquoted, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			if strings.HasPrefix(unquoted, modulePrefix) {
				imps = append(imps, strings.TrimPrefix(unquoted, modulePrefix))
			}
		}
		files = append(files, packageFile{
			pkg:     pkgPrefix + "/" + dir,
			relPath: pkgPrefix + "/" + rel,
			imports: imps,
			astFile: parsed,
		})
		return nil
	})
	if err != nil {
		t.Fatalf("scan %s/: %v", pkgPrefix, err)
	}
	if len(files) == 0 {
		t.Fatalf("expected non-empty Go source list under %s/", pkgPrefix)
	}
	return files
}

func scanInternalFiles(t *testing.T) []packageFile {
	t.Helper()
	return scanPackageTree(t, ".", "internal")
}

func scanRepoFiles(t *testing.T) []packageFile {
	t.Helper()
	return append(scanInternalFiles(t), scanPackageTree(t, "../cmd", "cmd")...)
}

func TestCoreHasNoInternalDependencies(t *testing.T) {
	for _, errMsg := range checkCoreNoInternalDeps(scanInternalFiles(t)) {
		t.Error(errMsg)
	}
}

func checkCoreNoInternalDeps(files []packageFile) []string {
	var errs []string
	for _, f := range files {
		if f.pkg != "internal/core" {
			continue
		}
		for _, imp := range f.imports {
			errs = append(errs, fmt.Sprintf("%s must not import internal package %q (core is the dependency root)", f.relPath, imp))
		}
	}
	return errs
}

var layerForbiddenMatrix = map[string][]string{
		"internal/plugins": {
			"internal/flow",
			"internal/role",
			"internal/agentrt",
			"internal/finish",
			"internal/installer",
			"internal/wizard",
			"internal/usage",
		},
		"internal/flow": {
			"internal/plugins",
			"internal/agentrt",
			"internal/installer",
			"internal/wizard",
			"internal/ext",
		},
		"internal/worktree": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/workspace",
			"internal/finish",
			"internal/ext",
		},
		"internal/guardrails": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/workspace",
			"internal/ext",
		},
		"internal/ask": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/ext",
		},
		"internal/slop": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/ext",
		},
		"internal/council": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/workspace",
			"internal/finish",
			"internal/ext",
			"internal/installer",
			"internal/wizard",
		},
		"internal/dump": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/workspace",
			"internal/finish",
			"internal/ext",
		},
		"internal/usage": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/workspace",
			"internal/finish",
			"internal/ext",
			"internal/dump",
			"internal/installer",
			"internal/wizard",
		},
		"internal/ext": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/finish",
			"internal/installer",
			"internal/wizard",
			"internal/preview",
			"internal/dump",
			"internal/worktree",
			"internal/guardrails",
			"internal/ask",
			"internal/slop",
			"internal/council",
		},
		"internal/role": {
			"internal/flow",
			"internal/plugins",
			"internal/agentrt",
			"internal/finish",
			"internal/ext",
		},
		"internal/workspace": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/finish",
			"internal/ext",
		},
		"internal/finish": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
		},
		"internal/agentrt": {
			"internal/flow",
			"internal/plugins",
			"internal/finish",
			"internal/ext",
		},
		"internal/installer": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/finish",
			"internal/ext",
			"internal/wizard",
			"internal/preview",
			"internal/dump",
			"internal/usage",
			"internal/council",
		},
		"internal/wizard": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/finish",
			"internal/ext",
			"internal/preview",
			"internal/dump",
			"internal/usage",
			"internal/council",
		},
		"cmd/buildversion": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/finish",
			"internal/ext",
			"internal/installer",
			"internal/wizard",
			"internal/workspace",
			"internal/worktree",
			"internal/preview",
			"internal/guardrails",
			"internal/dump",
			"internal/ask",
			"internal/slop",
			"internal/usage",
			"internal/updater",
			"internal/templates",
			"internal/council",
		},
		"cmd/changelog": {
			"internal/core",
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/finish",
			"internal/ext",
			"internal/installer",
			"internal/wizard",
			"internal/workspace",
			"internal/worktree",
			"internal/preview",
			"internal/guardrails",
			"internal/dump",
			"internal/ask",
			"internal/slop",
			"internal/usage",
			"internal/updater",
			"internal/templates",
			"internal/council",
			"internal/bench",
			"internal/testutil",
		},
		"internal/templates": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/workspace",
			"internal/finish",
			"internal/ext",
			"internal/installer",
			"internal/wizard",
			"internal/worktree",
			"internal/preview",
			"internal/guardrails",
			"internal/dump",
			"internal/ask",
			"internal/slop",
			"internal/usage",
			"internal/updater",
			"internal/council",
		},
		"internal/preview": {
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/finish",
			"internal/ext",
			"internal/installer",
			"internal/wizard",
			"internal/worktree",
			"internal/guardrails",
			"internal/dump",
			"internal/ask",
			"internal/slop",
			"internal/usage",
			"internal/updater",
			"internal/templates",
			"internal/council",
		},
		"internal/updater": {
			"internal/core",
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/finish",
			"internal/ext",
			"internal/installer",
			"internal/wizard",
			"internal/workspace",
			"internal/worktree",
			"internal/preview",
			"internal/guardrails",
			"internal/dump",
			"internal/ask",
			"internal/slop",
			"internal/templates",
			"internal/council",
		},
		"internal/bench": {
			"internal/flow",
			"internal/finish",
			"internal/installer",
			"internal/wizard",
			"internal/ext",
			"internal/dump",
			"internal/preview",
			"internal/council",
			"internal/ask",
			"internal/guardrails",
			"internal/worktree",
			"internal/workspace",
			"internal/updater",
		},
		"internal/testutil": {
			"internal/core",
			"internal/flow",
			"internal/plugins",
			"internal/role",
			"internal/agentrt",
			"internal/finish",
			"internal/ext",
			"internal/installer",
			"internal/wizard",
			"internal/workspace",
			"internal/worktree",
			"internal/preview",
			"internal/guardrails",
			"internal/dump",
			"internal/ask",
			"internal/slop",
			"internal/usage",
			"internal/updater",
			"internal/templates",
			"internal/council",
		},
	}

func TestLayerBoundaries(t *testing.T) {
	repoFiles := scanRepoFiles(t)
	for _, errMsg := range checkLayerBoundaries(repoFiles) {
		t.Error(errMsg)
	}
}

func checkLayerBoundaries(repoFiles []packageFile) []string {
	var errs []string
	for _, f := range repoFiles {
		if strings.HasPrefix(f.pkg, "internal/") && f.pkg != "internal/core" {
			if _, ok := layerForbiddenMatrix[f.pkg]; !ok {
				errs = append(errs, fmt.Sprintf("package %s is missing from TestLayerBoundaries matrix", f.pkg))
			}
		}
		if strings.HasPrefix(f.pkg, "internal/") {
			for _, imp := range f.imports {
				if strings.HasPrefix(imp, "cmd/") {
					errs = append(errs, fmt.Sprintf("%s must not import cmd package %q", f.relPath, imp))
				}
			}
		}
		for _, imp := range f.imports {
			if imp == "internal/testutil" || strings.HasPrefix(imp, "internal/testutil/") {
				errs = append(errs, fmt.Sprintf("%s (%s) must not import test-only package %q", f.relPath, f.pkg, imp))
			}
			if f.pkg != "internal/bench" && strings.HasPrefix(f.pkg, "internal/") && (imp == "internal/bench" || strings.HasPrefix(imp, "internal/bench/")) {
				errs = append(errs, fmt.Sprintf("%s (%s) must not import benchmark package %q", f.relPath, f.pkg, imp))
			}
		}
		denied, ok := layerForbiddenMatrix[f.pkg]
		if !ok {
			continue
		}
		for _, imp := range f.imports {
			for _, bad := range denied {
				if imp == bad || strings.HasPrefix(imp, bad+"/") {
					errs = append(errs, fmt.Sprintf("layer violation: %s (%s) imports forbidden package %q", f.relPath, f.pkg, imp))
				}
			}
		}
	}
	return errs
}

func TestOnlyCoreExecutesGitDirectly(t *testing.T) {
	for _, errMsg := range checkOnlyCoreExecutesGit(scanRepoFiles(t)) {
		t.Error(errMsg)
	}
}

func checkOnlyCoreExecutesGit(files []packageFile) []string {
	var errs []string
	for _, f := range files {
		if f.relPath == "internal/core/git.go" {
			continue
		}
		ast.Inspect(f.astFile, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok || ident.Name != "exec" {
				return true
			}
			var cmdArgIdx int
			switch sel.Sel.Name {
			case "Command":
				cmdArgIdx = 0
			case "CommandContext":
				cmdArgIdx = 1
			default:
				return true
			}
			if len(call.Args) <= cmdArgIdx {
				return true
			}
			lit, ok := call.Args[cmdArgIdx].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if val, err := strconv.Unquote(lit.Value); err == nil && val == "git" {
				errs = append(errs, fmt.Sprintf("%s calls exec.%s(\"git\", ...) directly; use core.GitRunner instead", f.relPath, sel.Sel.Name))
			}
			return true
		})
	}
	return errs
}

type archBaseline struct {
	EnvRoots        []string       `json:"env_roots"`
	LegacyEnvCounts map[string]int `json:"legacy_env_counts"`
}

func loadArchBaseline(t *testing.T) archBaseline {
	t.Helper()
	data, err := os.ReadFile("arch_baseline.json")
	if err != nil {
		t.Fatalf("read arch_baseline.json: %v", err)
	}
	var b archBaseline
	if err := json.Unmarshal(data, &b); err != nil {
		t.Fatalf("parse arch_baseline.json: %v", err)
	}
	return b
}

func TestEnvAccessPolicy(t *testing.T) {
	baseline := loadArchBaseline(t)
	for _, errMsg := range checkEnvAccessPolicy(scanRepoFiles(t), baseline) {
		t.Error(errMsg)
	}
}

func checkEnvAccessPolicy(files []packageFile, baseline archBaseline) []string {
	var errs []string
	rootSet := make(map[string]bool, len(baseline.EnvRoots))
	for _, r := range baseline.EnvRoots {
		if r == "" {
			errs = append(errs, "arch_baseline.json: empty entry in env_roots")
			continue
		}
		rootSet[r] = true
	}
	for pkg, limit := range baseline.LegacyEnvCounts {
		if limit <= 0 {
			errs = append(errs, fmt.Sprintf("arch_baseline.json: legacy_env_counts[%q] must be > 0, got %d", pkg, limit))
		}
		if rootSet[pkg] {
			errs = append(errs, fmt.Sprintf("arch_baseline.json: %q cannot appear in both env_roots and legacy_env_counts", pkg))
		}
		for r := range rootSet {
			if strings.HasPrefix(r, pkg+"/") || strings.HasPrefix(pkg, r+"/") {
				errs = append(errs, fmt.Sprintf("arch_baseline.json: overlap between env_roots %q and legacy_env_counts %q", r, pkg))
			}
		}
	}

	counts := make(map[string]int)
	for _, f := range files {
		if rootSet[f.relPath] || rootSet[f.pkg] {
			continue
		}
		calls := countEnvCallsInFile(f.astFile)
		if calls > 0 {
			counts[f.pkg] += calls
		}
	}

	for pkg, limit := range baseline.LegacyEnvCounts {
		actual := counts[pkg]
		if actual > limit {
			errs = append(errs, fmt.Sprintf("env_policy: %s has %d os.Getenv/os.LookupEnv calls, exceeding legacy_env_counts (%d)", pkg, actual, limit))
		} else if actual < limit {
			errs = append(errs, fmt.Sprintf("env_policy ratchet-down: %s now has %d os.Getenv/os.LookupEnv calls (< baseline %d); lower ceiling in internal/arch_baseline.json", pkg, actual, limit))
		}
	}

	var strictViolations []string
	for pkg, actual := range counts {
		if _, isLegacy := baseline.LegacyEnvCounts[pkg]; isLegacy {
			continue
		}
		strictViolations = append(strictViolations, fmt.Sprintf("env_policy strict_zero: %s has %d os.Getenv/os.LookupEnv call(s), want 0", pkg, actual))
	}
	sort.Strings(strictViolations)
	errs = append(errs, strictViolations...)
	return errs
}

func countEnvCallsInFile(astFile *ast.File) int {
	if astFile == nil {
		return 0
	}
	osIdents := make(map[string]bool)
	dotImport := false
	for _, imp := range astFile.Imports {
		unquoted, err := strconv.Unquote(imp.Path.Value)
		if err != nil || unquoted != "os" {
			continue
		}
		if imp.Name == nil {
			osIdents["os"] = true
		} else if imp.Name.Name == "." {
			dotImport = true
		} else if imp.Name.Name != "_" {
			osIdents[imp.Name.Name] = true
		}
	}
	if len(osIdents) == 0 && !dotImport {
		return 0
	}
	count := 0
	ast.Inspect(astFile, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			ident, ok := fn.X.(*ast.Ident)
			if ok && osIdents[ident.Name] && (fn.Sel.Name == "Getenv" || fn.Sel.Name == "LookupEnv") {
				count++
			}
		case *ast.Ident:
			if dotImport && (fn.Name == "Getenv" || fn.Name == "LookupEnv") {
				count++
			}
		}
		return true
	})
	return count
}

func parseSyntheticFile(t *testing.T, pkg, relPath, src string) packageFile {
	t.Helper()
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", relPath, err)
	}
	var imps []string
	for _, imp := range parsed.Imports {
		unquoted, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if strings.HasPrefix(unquoted, modulePrefix) {
			imps = append(imps, strings.TrimPrefix(unquoted, modulePrefix))
		}
	}
	return packageFile{
		pkg:     pkg,
		relPath: relPath,
		imports: imps,
		astFile: parsed,
	}
}

func TestArchitectureCanaries(t *testing.T) {
	// 1. internal/core importing internal/* must fail.
	coreViol := parseSyntheticFile(t, "internal/core", "internal/core/bad.go", `package core
import _ "yah/internal/flow"
`)
	if errs := checkCoreNoInternalDeps([]packageFile{coreViol}); len(errs) == 0 {
		t.Fatal("canary failed: internal/core importing internal/flow was not caught")
	}

	// 2. Forbidden layer import and internal/* -> cmd/* must fail.
	layerViol := parseSyntheticFile(t, "internal/plugins", "internal/plugins/bad.go", `package plugins
import _ "yah/internal/flow"
`)
	if errs := checkLayerBoundaries([]packageFile{layerViol}); len(errs) == 0 {
		t.Fatal("canary failed: internal/plugins importing internal/flow was not caught")
	}
	cmdViol := parseSyntheticFile(t, "internal/flow", "internal/flow/bad.go", `package flow
import _ "yah/cmd/yah"
`)
	if errs := checkLayerBoundaries([]packageFile{cmdViol}); len(errs) == 0 {
		t.Fatal("canary failed: internal/flow importing cmd/yah was not caught")
	}

	// 3. Direct exec.Command("git", ...) and exec.CommandContext(ctx, "git", ...) must fail.
	execCmdViol := parseSyntheticFile(t, "internal/flow", "internal/flow/exec_bad.go", `package flow
import "os/exec"
func bad() { _ = exec.Command("git", "status") }
`)
	if errs := checkOnlyCoreExecutesGit([]packageFile{execCmdViol}); len(errs) == 0 {
		t.Fatal("canary failed: exec.Command(\"git\", ...) was not caught")
	}
	execCtxViol := parseSyntheticFile(t, "internal/flow", "internal/flow/exec_ctx_bad.go", `package flow
import (
	"context"
	"os/exec"
)
func bad(ctx context.Context) { _ = exec.CommandContext(ctx, "git", "status") }
`)
	if errs := checkOnlyCoreExecutesGit([]packageFile{execCtxViol}); len(errs) == 0 {
		t.Fatal("canary failed: exec.CommandContext(ctx, \"git\", ...) was not caught")
	}

	// 4. os.Getenv / os.LookupEnv (including alias import) in strict_zero package,
	// non-allowlisted core file, exceeding legacy_env_counts, and unratcheted ratchet-down.
	base := archBaseline{
		EnvRoots:        []string{"internal/core/orca.go"},
		LegacyEnvCounts: map[string]int{"internal/installer": 2},
	}

	strictZeroViol := parseSyntheticFile(t, "internal/flow", "internal/flow/env_bad.go", `package flow
import myos "os"
func bad() string {
	_, _ = myos.LookupEnv("X")
	return myos.Getenv("Y")
}
`)
	if errs := checkEnvAccessPolicy([]packageFile{strictZeroViol}, archBaseline{EnvRoots: []string{"internal/core/orca.go"}}); len(errs) == 0 {
		t.Fatal("canary failed: aliased os.Getenv/LookupEnv in strict_zero package was not caught")
	}

	coreOtherViol := parseSyntheticFile(t, "internal/core", "internal/core/other.go", `package core
import "os"
func bad() string { return os.Getenv("X") }
`)
	if errs := checkEnvAccessPolicy([]packageFile{coreOtherViol}, archBaseline{EnvRoots: []string{"internal/core/orca.go"}}); len(errs) == 0 {
		t.Fatal("canary failed: os.Getenv in non-allowlisted internal/core/other.go was not caught")
	}

	legacyExceed := parseSyntheticFile(t, "internal/installer", "internal/installer/exceed.go", `package installer
import "os"
func bad() {
	_ = os.Getenv("A")
	_ = os.Getenv("B")
	_, _ = os.LookupEnv("C")
}
`)
	if errs := checkEnvAccessPolicy([]packageFile{legacyExceed}, base); len(errs) == 0 {
		t.Fatal("canary failed: exceeding legacy_env_counts was not caught")
	}

	legacyRatchetDown := parseSyntheticFile(t, "internal/installer", "internal/installer/less.go", `package installer
import "os"
func ok() { _ = os.Getenv("A") }
`)
	if errs := checkEnvAccessPolicy([]packageFile{legacyRatchetDown}, base); len(errs) == 0 {
		t.Fatal("canary failed: unratcheted decrease below legacy_env_counts was not caught")
	}

	// 5. Production code importing internal/testutil must fail.
	prodTestutilViol := parseSyntheticFile(t, "internal/flow", "internal/flow/testutil_bad.go", `package flow
import _ "yah/internal/testutil"
`)
	if errs := checkLayerBoundaries([]packageFile{prodTestutilViol}); len(errs) == 0 {
		t.Fatal("canary failed: internal/flow importing internal/testutil was not caught")
	}
	cmdTestutilViol := parseSyntheticFile(t, "cmd/yah", "cmd/yah/testutil_bad.go", `package main
import _ "yah/internal/testutil"
`)
	if errs := checkLayerBoundaries([]packageFile{cmdTestutilViol}); len(errs) == 0 {
		t.Fatal("canary failed: cmd/yah importing internal/testutil was not caught")
	}

	// 6. Test package without TestMain calling testutil.RunWithIsolatedHome must fail.
	noTestMain := parseSyntheticFile(t, "internal/fake", "internal/fake/fake_test.go", `package fake
import "testing"
func TestSomething(t *testing.T) {}
`)
	if errs := checkTestPackagesIsolateHome(map[string][]*ast.File{"internal/fake": {noTestMain.astFile}}); len(errs) == 0 {
		t.Fatal("canary failed: test package without TestMain was not caught")
	}
	badTestMain := parseSyntheticFile(t, "internal/fake", "internal/fake/main_test.go", `package fake
import (
	"os"
	"testing"
)
func TestMain(m *testing.M) { os.Exit(m.Run()) }
`)
	if errs := checkTestPackagesIsolateHome(map[string][]*ast.File{"internal/fake": {badTestMain.astFile}}); len(errs) == 0 {
		t.Fatal("canary failed: TestMain without testutil.RunWithIsolatedHome was not caught")
	}
}

func TestAllTestPackagesIsolateHome(t *testing.T) {
	testDirs := scanTestPackages(t)
	for _, errMsg := range checkTestPackagesIsolateHome(testDirs) {
		t.Error(errMsg)
	}
}

func scanTestPackages(t *testing.T) map[string][]*ast.File {
	t.Helper()
	dirs := make(map[string][]*ast.File)
	scan := func(rootDir, pkgPrefix string) {
		root, err := filepath.Abs(rootDir)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		err = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "files" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			dir := filepath.ToSlash(filepath.Dir(rel))
			pkg := pkgPrefix
			if dir != "." {
				pkg = pkgPrefix + "/" + dir
			}
			parsed, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			dirs[pkg] = append(dirs[pkg], parsed)
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s test files: %v", pkgPrefix, err)
		}
	}
	scan(".", "internal")
	scan("../cmd", "cmd")
	if len(dirs) == 0 {
		t.Fatal("expected non-empty test package list")
	}
	return dirs
}

func checkTestPackagesIsolateHome(testDirs map[string][]*ast.File) []string {
	var pkgs []string
	for pkg := range testDirs {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)

	var errs []string
	for _, pkg := range pkgs {
		if pkg == "internal/testutil" {
			continue
		}
		ok := false
		for _, f := range testDirs[pkg] {
			if fileHasIsolatedTestMain(f) {
				ok = true
				break
			}
		}
		if !ok {
			errs = append(errs, fmt.Sprintf("%s: test package must define func TestMain(m *testing.M) calling yah/internal/testutil.RunWithIsolatedHome", pkg))
		}
	}
	return errs
}

func fileHasIsolatedTestMain(astFile *ast.File) bool {
	if astFile == nil {
		return false
	}
	testutilIdents := make(map[string]bool)
	dotImport := false
	for _, imp := range astFile.Imports {
		unquoted, err := strconv.Unquote(imp.Path.Value)
		if err != nil || unquoted != modulePrefix+"internal/testutil" {
			continue
		}
		if imp.Name == nil {
			testutilIdents["testutil"] = true
		} else if imp.Name.Name == "." {
			dotImport = true
		} else if imp.Name.Name != "_" {
			testutilIdents[imp.Name.Name] = true
		}
	}
	if len(testutilIdents) == 0 && !dotImport {
		return false
	}
	for _, decl := range astFile.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "TestMain" || fn.Body == nil {
			continue
		}
		if !isTestMainSignature(fn.Type) {
			continue
		}
		found := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch callee := call.Fun.(type) {
			case *ast.SelectorExpr:
				ident, ok := callee.X.(*ast.Ident)
				if ok && testutilIdents[ident.Name] && callee.Sel.Name == "RunWithIsolatedHome" {
					found = true
					return false
				}
			case *ast.Ident:
				if dotImport && callee.Name == "RunWithIsolatedHome" {
					found = true
					return false
				}
			}
			return true
		})
		if found {
			return true
		}
	}
	return false
}

func isTestMainSignature(ft *ast.FuncType) bool {
	if ft == nil || ft.Params == nil || len(ft.Params.List) != 1 || ft.Results != nil {
		return false
	}
	param := ft.Params.List[0]
	if len(param.Names) > 1 {
		return false
	}
	star, ok := param.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	return ok && ident.Name == "testing" && sel.Sel.Name == "M"
}
