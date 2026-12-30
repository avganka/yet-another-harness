package internal_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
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
	for _, f := range scanInternalFiles(t) {
		if f.pkg != "internal/core" {
			continue
		}
		for _, imp := range f.imports {
			t.Errorf("%s must not import internal package %q (core is the dependency root)", f.relPath, imp)
		}
	}
}

func TestLayerBoundaries(t *testing.T) {
	forbidden := map[string][]string{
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
	}

	repoFiles := scanRepoFiles(t)
	for _, f := range repoFiles {
		if strings.HasPrefix(f.pkg, "internal/") && f.pkg != "internal/core" {
			if _, ok := forbidden[f.pkg]; !ok {
				t.Errorf("package %s is missing from TestLayerBoundaries matrix", f.pkg)
			}
		}
		if strings.HasPrefix(f.pkg, "internal/") {
			for _, imp := range f.imports {
				if strings.HasPrefix(imp, "cmd/") {
					t.Errorf("%s must not import cmd package %q", f.relPath, imp)
				}
			}
		}
		denied, ok := forbidden[f.pkg]
		if !ok {
			continue
		}
		for _, imp := range f.imports {
			for _, bad := range denied {
				if imp == bad || strings.HasPrefix(imp, bad+"/") {
					t.Errorf("layer violation: %s (%s) imports forbidden package %q", f.relPath, f.pkg, imp)
				}
			}
		}
	}
}

func TestOnlyCoreExecutesGitDirectly(t *testing.T) {
	for _, f := range scanRepoFiles(t) {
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
				t.Errorf("%s calls exec.%s(\"git\", ...) directly; use core.GitRunner instead", f.relPath, sel.Sel.Name)
			}
			return true
		})
	}
}
