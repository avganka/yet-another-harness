package slop

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// CodeFinding describes a deterministic Go AST code/test slop finding.
type CodeFinding struct {
	File     string
	Line     int
	Category string
	Symbol   string
	Snippet  string
}

var builtinCodeCategories = []string{
	"duplicate-test-bodies",
	"forwarding-functions",
	"identical-functions",
	"mock-only-tests",
	"skipped-tests",
}

// BuiltinCodeCategories returns the sorted list of built-in Go AST code-slop categories.
func BuiltinCodeCategories() []string {
	out := make([]string, len(builtinCodeCategories))
	copy(out, builtinCodeCategories)
	return out
}

var generatedHeaderRe = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)

var stubSkipReasons = map[string]bool{
	"todo":     true,
	"wip":      true,
	"fixme":    true,
	"skip":     true,
	"skipped":  true,
	"temp":     true,
	"tmp":      true,
	"disabled": true,
	"broken":   true,
	"flaky":    true,
	"tbd":      true,
	"xxx":      true,
}

var stdlibRoots = map[string]bool{
	"archive":   true,
	"bufio":     true,
	"builtin":   true,
	"bytes":     true,
	"cmp":       true,
	"compress":  true,
	"container": true,
	"context":   true,
	"crypto":    true,
	"database":  true,
	"debug":     true,
	"embed":     true,
	"encoding":  true,
	"errors":    true,
	"expvar":    true,
	"flag":      true,
	"fmt":       true,
	"go":        true,
	"hash":      true,
	"html":      true,
	"image":     true,
	"index":     true,
	"internal":  true,
	"io":        true,
	"iter":      true,
	"log":       true,
	"maps":      true,
	"math":      true,
	"mime":      true,
	"net":       true,
	"os":        true,
	"path":      true,
	"plugin":    true,
	"reflect":   true,
	"regexp":    true,
	"runtime":   true,
	"slices":    true,
	"sort":      true,
	"strconv":   true,
	"strings":   true,
	"structs":   true,
	"sync":      true,
	"syscall":   true,
	"testing":   true,
	"text":      true,
	"time":      true,
	"unicode":   true,
	"unique":    true,
	"unsafe":    true,
	"vendor":    true,
	"weak":      true,
}

var goBuiltins = map[string]bool{
	"append": true, "cap": true, "clear": true, "close": true, "complex": true,
	"copy": true, "delete": true, "imag": true, "len": true, "make": true,
	"max": true, "min": true, "new": true, "panic": true, "print": true,
	"println": true, "real": true, "recover": true,
	"any": true, "bool": true, "byte": true, "comparable": true,
	"complex64": true, "complex128": true, "error": true,
	"float32": true, "float64": true,
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"rune": true, "string": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true, "uintptr": true,
}

type parsedGoFile struct {
	origPath string
	slash    string
	pkgDir   string
	isTest   bool
	file     *ast.File
	imports  map[string]string // local alias -> import path
}

type pkgGroup struct {
	files     []*parsedGoFile
	prodFuncs map[string]bool
	prodTypes map[string]bool
	prodVars  map[string]bool
	testFuncs map[string]*ast.FuncDecl
	mockSyms  map[string]bool
}

// ScanGoFiles runs deterministic Go AST checks for the 5 built-in code-slop categories.
func ScanGoFiles(files map[string][]byte, rules *ProjectRules) ([]CodeFinding, error) {
	if len(files) == 0 {
		return nil, nil
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	fset := token.NewFileSet()
	pkgs := make(map[string]*pkgGroup)

	for _, origPath := range paths {
		slash := filepath.ToSlash(origPath)
		if !strings.HasSuffix(slash, ".go") || IsIgnoredGoPath(slash) {
			continue
		}
		src := files[origPath]
		if isGeneratedGoSource(src) {
			continue
		}
		af, err := parser.ParseFile(fset, origPath, src, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", origPath, err)
		}
		pkgDir := path.Dir(slash)
		pg := pkgs[pkgDir]
		if pg == nil {
			pg = &pkgGroup{
				prodFuncs: make(map[string]bool),
				prodTypes: make(map[string]bool),
				prodVars:  make(map[string]bool),
				testFuncs: make(map[string]*ast.FuncDecl),
				mockSyms:  make(map[string]bool),
			}
			pkgs[pkgDir] = pg
		}
		pf := &parsedGoFile{
			origPath: origPath,
			slash:    slash,
			pkgDir:   pkgDir,
			isTest:   strings.HasSuffix(slash, "_test.go"),
			file:     af,
			imports:  collectFileImports(af),
		}
		pg.files = append(pg.files, pf)
		indexPackageSymbols(pg, pf)
	}

	var findings []CodeFinding
	pkgDirs := make([]string, 0, len(pkgs))
	for d := range pkgs {
		pkgDirs = append(pkgDirs, d)
	}
	sort.Strings(pkgDirs)

	var dupTestCandidates []bodyCandidate
	var identFuncCandidates []bodyCandidate

	for _, d := range pkgDirs {
		pg := pkgs[d]
		for _, pf := range pg.files {
			if pf.isTest {
				if !rules.isCategoryDisabled("skipped-tests") {
					findings = append(findings, scanSkippedTests(fset, pf)...)
				}
				if !rules.isCategoryDisabled("mock-only-tests") {
					findings = append(findings, scanMockOnlyTests(fset, pg, pf)...)
				}
				if !rules.isCategoryDisabled("duplicate-test-bodies") {
					dupTestCandidates = append(dupTestCandidates, collectDuplicateTestCandidates(fset, pf)...)
				}
			} else {
				if !rules.isCategoryDisabled("forwarding-functions") {
					findings = append(findings, scanForwardingFunctions(fset, pg, pf)...)
				}
				if !rules.isCategoryDisabled("identical-functions") {
					identFuncCandidates = append(identFuncCandidates, collectIdenticalFuncCandidates(fset, pf)...)
				}
			}
		}
	}

	if !rules.isCategoryDisabled("duplicate-test-bodies") {
		findings = append(findings, groupDuplicateCandidates("duplicate-test-bodies", dupTestCandidates)...)
	}
	if !rules.isCategoryDisabled("identical-functions") {
		findings = append(findings, groupDuplicateCandidates("identical-functions", identFuncCandidates)...)
	}

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		if findings[i].Category != findings[j].Category {
			return findings[i].Category < findings[j].Category
		}
		return findings[i].Symbol < findings[j].Symbol
	})
	return findings, nil
}

// IsIgnoredGoPath reports whether a slash-separated path resides in vendor/ or testdata/.
func IsIgnoredGoPath(slash string) bool {
	parts := strings.Split(slash, "/")
	for _, p := range parts {
		if p == "vendor" || p == "testdata" {
			return true
		}
	}
	return false
}

func isGeneratedGoSource(src []byte) bool {
	for _, line := range bytes.Split(src, []byte("\n")) {
		trimmed := strings.TrimRight(string(line), "\r")
		if generatedHeaderRe.MatchString(trimmed) {
			return true
		}
		s := strings.TrimSpace(trimmed)
		if strings.HasPrefix(s, "package ") {
			break
		}
	}
	return false
}

func collectFileImports(af *ast.File) map[string]string {
	imps := make(map[string]string, len(af.Imports))
	for _, imp := range af.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if imp.Name != nil {
			alias = imp.Name.Name
		} else {
			alias = path.Base(p)
		}
		if alias == "" || alias == "_" || alias == "." {
			continue
		}
		imps[alias] = p
	}
	return imps
}

func indexPackageSymbols(pg *pkgGroup, pf *parsedGoFile) {
	for _, decl := range pf.file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name == nil || d.Name.Name == "_" {
				continue
			}
			name := d.Name.Name
			if pf.isTest {
				if d.Recv == nil {
					pg.testFuncs[name] = d
					if isMockName(name) {
						pg.mockSyms[name] = true
					}
				}
			} else if d.Recv == nil {
				pg.prodFuncs[name] = true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Name == nil || s.Name.Name == "_" {
						continue
					}
					if pf.isTest {
						if isMockName(s.Name.Name) {
							pg.mockSyms[s.Name.Name] = true
						}
					} else {
						pg.prodTypes[s.Name.Name] = true
					}
				case *ast.ValueSpec:
					for _, id := range s.Names {
						if id == nil || id.Name == "_" {
							continue
						}
						if pf.isTest {
							if isMockName(id.Name) {
								pg.mockSyms[id.Name] = true
							}
						} else {
							pg.prodVars[id.Name] = true
						}
					}
				}
			}
		}
	}
}

func isMockName(name string) bool {
	low := strings.ToLower(name)
	return strings.Contains(low, "mock") || strings.Contains(low, "fake") || strings.Contains(low, "stub")
}

func isMockImportPath(impPath string) bool {
	low := strings.ToLower(impPath)
	for _, marker := range []string{"gomock", "testify/mock", "sqlmock", "httpmock", "mockery"} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	base := path.Base(low)
	return base == "mock" || base == "mocks" || base == "fake" || base == "fakes" || base == "stub" || base == "stubs"
}

func isStdlibImport(impPath string) bool {
	if impPath == "" {
		return false
	}
	first := impPath
	if idx := strings.IndexByte(impPath, '/'); idx >= 0 {
		first = impPath[:idx]
	}
	if strings.Contains(first, ".") {
		return false
	}
	return stdlibRoots[first]
}

// --- Rule 1: skipped-tests ---

func scanSkippedTests(fset *token.FileSet, pf *parsedGoFile) []CodeFinding {
	var findings []CodeFinding
	for _, decl := range pf.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || fn.Name == nil {
			continue
		}
		if !isTestEntryName(fn.Name.Name) {
			continue
		}
		topUnconditional := make(map[*ast.CallExpr]bool)
		collectUnconditionalSkips(fn.Body, topUnconditional)

		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			method := sel.Sel.Name
			if method != "Skip" && method != "Skipf" && method != "SkipNow" {
				return true
			}
			badReason, reasonDesc := isBadSkipCall(method, call.Args)
			if badReason || topUnconditional[call] {
				line := fset.Position(call.Pos()).Line
				snip := reasonDesc
				if !badReason && topUnconditional[call] {
					snip = fmt.Sprintf("безусловный %s без условия", method)
				}
				findings = append(findings, CodeFinding{
					File:     pf.origPath,
					Line:     line,
					Category: "skipped-tests",
					Symbol:   fn.Name.Name,
					Snippet:  snip,
				})
			}
			return true
		})
	}
	return findings
}

func isTestEntryName(name string) bool {
	return strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Benchmark") || strings.HasPrefix(name, "Fuzz")
}

func collectUnconditionalSkips(body *ast.BlockStmt, out map[*ast.CallExpr]bool) {
	if body == nil {
		return
	}
	for _, stmt := range body.List {
		switch s := stmt.(type) {
		case *ast.BlockStmt:
			collectUnconditionalSkips(s, out)
		case *ast.ExprStmt:
			if call, ok := s.X.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					switch sel.Sel.Name {
					case "Skip", "Skipf", "SkipNow":
						out[call] = true
					case "Run":
						for _, arg := range call.Args {
							if lit, ok := arg.(*ast.FuncLit); ok && lit.Body != nil {
								collectUnconditionalSkips(lit.Body, out)
							}
						}
					}
				}
			}
		}
	}
}

func isBadSkipCall(method string, args []ast.Expr) (bool, string) {
	if method == "SkipNow" {
		return true, "SkipNow() без причины"
	}
	if len(args) == 0 {
		return true, fmt.Sprintf("%s() без аргументов", method)
	}
	lit, ok := args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false, ""
	}
	val, err := strconv.Unquote(lit.Value)
	if err != nil {
		return false, ""
	}
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return true, fmt.Sprintf("%s() с пустой строкой", method)
	}
	if stubSkipReasons[strings.ToLower(trimmed)] {
		return true, fmt.Sprintf("%s(%q) с заглушечной причиной", method, trimmed)
	}
	return false, ""
}

// --- Rule 2: mock-only-tests ---

func scanMockOnlyTests(fset *token.FileSet, pg *pkgGroup, pf *parsedGoFile) []CodeFinding {
	var findings []CodeFinding
	for _, decl := range pf.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || fn.Name == nil {
			continue
		}
		if !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
			continue
		}
		usesMock, touchesProd := analyzeTestBody(pg, pf, fn.Body, make(map[string]bool))
		if usesMock && !touchesProd {
			findings = append(findings, CodeFinding{
				File:     pf.origPath,
				Line:     fset.Position(fn.Pos()).Line,
				Category: "mock-only-tests",
				Symbol:   fn.Name.Name,
				Snippet:  fmt.Sprintf("%s использует mock/fake/stub без обращения к продакшн-коду", fn.Name.Name),
			})
		}
	}
	return findings
}

func analyzeTestBody(pg *pkgGroup, pf *parsedGoFile, body *ast.BlockStmt, visited map[string]bool) (usesMock, touchesProd bool) {
	if body == nil {
		return false, false
	}
	var calledHelpers []string
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.SelectorExpr:
			if xIdent, ok := node.X.(*ast.Ident); ok {
				if isMockName(xIdent.Name) || pg.mockSyms[xIdent.Name] {
					usesMock = true
				}
				if impPath, isImp := pf.imports[xIdent.Name]; isImp {
					if isMockImportPath(impPath) {
						usesMock = true
					} else if !isStdlibImport(impPath) {
						touchesProd = true
					}
					return false
				}
				if pg.prodVars[xIdent.Name] || pg.prodTypes[xIdent.Name] {
					touchesProd = true
				}
			}
			// Continue inspecting node.X with the full visitor so chained calls
			// like helper().Do() or pkg.New().Do() are also analyzed.
			ast.Inspect(node.X, visit)
			return false
		case *ast.Ident:
			name := node.Name
			if isMockName(name) || pg.mockSyms[name] {
				usesMock = true
			}
			if impPath, isImp := pf.imports[name]; isImp {
				if isMockImportPath(impPath) {
					usesMock = true
				} else if !isStdlibImport(impPath) {
					touchesProd = true
				}
			}
			if !pg.mockSyms[name] && !isMockName(name) {
				if pg.prodFuncs[name] || pg.prodTypes[name] || pg.prodVars[name] {
					touchesProd = true
				}
			}
			if helper, ok := pg.testFuncs[name]; ok && helper != nil && !visited[name] {
				calledHelpers = append(calledHelpers, name)
			}
		}
		return true
	}
	ast.Inspect(body, visit)

	for _, hName := range calledHelpers {
		if visited[hName] {
			continue
		}
		visited[hName] = true
		helper := pg.testFuncs[hName]
		helperFile := findDeclFile(pg, helper)
		if helperFile == nil {
			helperFile = pf
		}
		hm, hp := analyzeTestBody(pg, helperFile, helper.Body, visited)
		usesMock = usesMock || hm
		touchesProd = touchesProd || hp
	}
	return usesMock, touchesProd
}

func findDeclFile(pg *pkgGroup, fn *ast.FuncDecl) *parsedGoFile {
	for _, f := range pg.files {
		for _, d := range f.file.Decls {
			if d == fn {
				return f
			}
		}
	}
	return nil
}

// --- Rule 3 & 4: duplicate-test-bodies & identical-functions ---

type bodyCandidate struct {
	file   string
	line   int
	symbol string
	key    string
}

func collectDuplicateTestCandidates(fset *token.FileSet, pf *parsedGoFile) []bodyCandidate {
	var out []bodyCandidate
	for _, decl := range pf.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || fn.Name == nil {
			continue
		}
		if !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
			continue
		}
		if len(fn.Body.List) >= 3 {
			rename := testParamMap(fn.Type)
			key := canonicalNode(fn.Body, rename)
			out = append(out, bodyCandidate{
				file:   pf.origPath,
				line:   fset.Position(fn.Pos()).Line,
				symbol: fn.Name.Name,
				key:    key,
			})
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Run" || len(call.Args) < 2 {
				return true
			}
			lit, ok := call.Args[1].(*ast.FuncLit)
			if !ok || lit.Body == nil || len(lit.Body.List) < 3 {
				return true
			}
			rename := testParamMap(lit.Type)
			key := canonicalNode(lit.Body, rename)
			out = append(out, bodyCandidate{
				file:   pf.origPath,
				line:   fset.Position(lit.Pos()).Line,
				symbol: fn.Name.Name + "/subtest",
				key:    key,
			})
			return true
		})
	}
	return out
}

func testParamMap(ft *ast.FuncType) map[string]string {
	m := make(map[string]string)
	if ft == nil || ft.Params == nil || len(ft.Params.List) == 0 {
		return m
	}
	first := ft.Params.List[0]
	if len(first.Names) > 0 && first.Names[0].Name != "_" {
		m[first.Names[0].Name] = "$T"
	}
	return m
}

func collectIdenticalFuncCandidates(fset *token.FileSet, pf *parsedGoFile) []bodyCandidate {
	var out []bodyCandidate
	for _, decl := range pf.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Name == nil {
			continue
		}
		name := fn.Name.Name
		if name == "init" || name == "main" || name == "_" {
			continue
		}
		if len(fn.Body.List) < 4 {
			continue
		}
		rename := funcParamRenameMap(fn)
		sigKey := canonicalSig(fn, rename)
		bodyKey := canonicalNode(fn.Body, rename)
		out = append(out, bodyCandidate{
			file:   pf.origPath,
			line:   fset.Position(fn.Pos()).Line,
			symbol: name,
			key:    sigKey + "|" + bodyKey,
		})
	}
	return out
}

func funcParamRenameMap(fn *ast.FuncDecl) map[string]string {
	m := make(map[string]string)
	if fn.Recv != nil {
		for _, field := range fn.Recv.List {
			for _, id := range field.Names {
				if id.Name != "_" {
					m[id.Name] = "$recv"
				}
			}
		}
	}
	idx := 0
	if fn.Type != nil && fn.Type.Params != nil {
		for _, field := range fn.Type.Params.List {
			for _, id := range field.Names {
				if id.Name != "_" {
					m[id.Name] = fmt.Sprintf("$p%d", idx)
					idx++
				}
			}
		}
	}
	rIdx := 0
	if fn.Type != nil && fn.Type.Results != nil {
		for _, field := range fn.Type.Results.List {
			for _, id := range field.Names {
				if id.Name != "_" {
					m[id.Name] = fmt.Sprintf("$r%d", rIdx)
					rIdx++
				}
			}
		}
	}
	return m
}

func canonicalSig(fn *ast.FuncDecl, rename map[string]string) string {
	var b strings.Builder
	if fn.Recv != nil {
		b.WriteString("recv:")
		for _, f := range fn.Recv.List {
			b.WriteString(canonicalNode(f.Type, rename))
			b.WriteByte(';')
		}
	}
	b.WriteString("params:")
	if fn.Type != nil && fn.Type.Params != nil {
		for _, f := range fn.Type.Params.List {
			count := len(f.Names)
			if count == 0 {
				count = 1
			}
			tStr := canonicalNode(f.Type, rename)
			for i := 0; i < count; i++ {
				b.WriteString(tStr)
				b.WriteByte(',')
			}
		}
	}
	b.WriteString("results:")
	if fn.Type != nil && fn.Type.Results != nil {
		for _, f := range fn.Type.Results.List {
			count := len(f.Names)
			if count == 0 {
				count = 1
			}
			tStr := canonicalNode(f.Type, rename)
			for i := 0; i < count; i++ {
				b.WriteString(tStr)
				b.WriteByte(',')
			}
		}
	}
	return b.String()
}

func canonicalNode(node ast.Node, rename map[string]string) string {
	if node == nil {
		return ""
	}
	var b strings.Builder
	writeCanonicalAST(&b, reflect.ValueOf(node), rename, false)
	return b.String()
}

func writeCanonicalAST(b *strings.Builder, v reflect.Value, rename map[string]string, isSel bool) {
	if !v.IsValid() {
		return
	}
	for v.Kind() == reflect.Interface || v.Kind() == reflect.Ptr {
		if v.IsNil() {
			b.WriteString("nil")
			return
		}
		v = v.Elem()
	}

	switch n := v.Addr().Interface().(type) {
	case *ast.Ident:
		name := n.Name
		if !isSel {
			if mapped, ok := rename[name]; ok {
				name = mapped
			}
		}
		b.WriteString("Ident(")
		b.WriteString(name)
		b.WriteByte(')')
		return
	case *ast.BasicLit:
		b.WriteString("Lit(")
		b.WriteString(n.Kind.String())
		b.WriteByte(':')
		b.WriteString(n.Value)
		b.WriteByte(')')
		return
	case *ast.SelectorExpr:
		b.WriteString("Sel(")
		writeCanonicalAST(b, reflect.ValueOf(n.X), rename, false)
		b.WriteByte('.')
		writeCanonicalAST(b, reflect.ValueOf(n.Sel), rename, true)
		b.WriteByte(')')
		return
	case *ast.KeyValueExpr:
		b.WriteString("KV(")
		// Preserve key identifier name if it's a struct field key, or normalize if not?
		// Struct field keys are not parameters, so normal handling is fine unless param shares name.
		writeCanonicalAST(b, reflect.ValueOf(n.Key), rename, true)
		b.WriteByte(':')
		writeCanonicalAST(b, reflect.ValueOf(n.Value), rename, false)
		b.WriteByte(')')
		return
	}

	switch v.Kind() {
	case reflect.Struct:
		t := v.Type()
		b.WriteString(t.Name())
		b.WriteByte('{')
		for i := 0; i < v.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			// Skip position, comment, and object fields.
			if f.Type == reflect.TypeOf(token.Pos(0)) ||
				f.Name == "Doc" || f.Name == "Comment" || f.Name == "Comments" || f.Name == "Obj" {
				continue
			}
			b.WriteString(f.Name)
			b.WriteByte('=')
			writeCanonicalAST(b, v.Field(i), rename, false)
			b.WriteByte(';')
		}
		b.WriteByte('}')
	case reflect.Slice:
		b.WriteByte('[')
		for i := 0; i < v.Len(); i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			writeCanonicalAST(b, v.Index(i), rename, false)
		}
		b.WriteByte(']')
	default:
		fmt.Fprintf(b, "%v", v.Interface())
	}
}

func groupDuplicateCandidates(category string, candidates []bodyCandidate) []CodeFinding {
	groups := make(map[string][]bodyCandidate)
	for _, c := range candidates {
		groups[c.key] = append(groups[c.key], c)
	}
	var findings []CodeFinding
	for _, grp := range groups {
		if len(grp) < 2 {
			continue
		}
		sort.Slice(grp, func(i, j int) bool {
			if grp[i].file != grp[j].file {
				return grp[i].file < grp[j].file
			}
			if grp[i].line != grp[j].line {
				return grp[i].line < grp[j].line
			}
			return grp[i].symbol < grp[j].symbol
		})
		orig := grp[0]
		for _, dup := range grp[1:] {
			findings = append(findings, CodeFinding{
				File:     dup.file,
				Line:     dup.line,
				Category: category,
				Symbol:   dup.symbol,
				Snippet:  fmt.Sprintf("%s совпадает с %s:%d (%s)", dup.symbol, orig.file, orig.line, orig.symbol),
			})
		}
	}
	return findings
}

// --- Rule 5: forwarding-functions ---

type funcParam struct {
	name     string
	variadic bool
}

func scanForwardingFunctions(fset *token.FileSet, pg *pkgGroup, pf *parsedGoFile) []CodeFinding {
	var findings []CodeFinding
	for _, decl := range pf.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || fn.Name == nil {
			continue
		}
		name := fn.Name.Name
		if name == "init" || name == "main" || name == "_" {
			continue
		}
		params, ok := extractNamedParams(fn.Type)
		if !ok || len(params) == 0 {
			continue
		}
		if len(fn.Body.List) != 1 {
			continue
		}
		call, ok := extractSingleForwardCall(fn.Body.List[0], fn.Type)
		if !ok {
			continue
		}
		if isTypeConversionOrBuiltin(call.Fun, pg) || isSelectorTypeConversion(call, fn.Type) {
			continue
		}
		if !argsMatchParams1to1(call, params) {
			continue
		}
		findings = append(findings, CodeFinding{
			File:     pf.origPath,
			Line:     fset.Position(fn.Pos()).Line,
			Category: "forwarding-functions",
			Symbol:   name,
			Snippet:  fmt.Sprintf("%s является 1:1 пробросом без дополнительной логики", name),
		})
	}
	return findings
}

func extractNamedParams(ft *ast.FuncType) ([]funcParam, bool) {
	if ft == nil || ft.Params == nil {
		return nil, false
	}
	var params []funcParam
	for _, field := range ft.Params.List {
		if len(field.Names) == 0 {
			return nil, false
		}
		_, isEllipsis := field.Type.(*ast.Ellipsis)
		for _, id := range field.Names {
			if id.Name == "_" {
				return nil, false
			}
			params = append(params, funcParam{
				name:     id.Name,
				variadic: isEllipsis,
			})
		}
	}
	return params, true
}

func extractSingleForwardCall(stmt ast.Stmt, ft *ast.FuncType) (*ast.CallExpr, bool) {
	switch s := stmt.(type) {
	case *ast.ReturnStmt:
		if len(s.Results) != 1 {
			return nil, false
		}
		call, ok := s.Results[0].(*ast.CallExpr)
		return call, ok
	case *ast.ExprStmt:
		if ft != nil && ft.Results != nil && len(ft.Results.List) > 0 {
			return nil, false
		}
		call, ok := s.X.(*ast.CallExpr)
		return call, ok
	default:
		return nil, false
	}
}

func isTypeConversionOrBuiltin(fun ast.Expr, pg *pkgGroup) bool {
	switch f := fun.(type) {
	case *ast.Ident:
		if goBuiltins[f.Name] || pg.prodTypes[f.Name] {
			return true
		}
		return false
	case *ast.SelectorExpr:
		return false
	default:
		return true
	}
}

func isSelectorTypeConversion(call *ast.CallExpr, ft *ast.FuncType) bool {
	if call == nil || ft == nil || len(call.Args) != 1 || ft.Results == nil || len(ft.Results.List) != 1 {
		return false
	}
	if len(ft.Results.List[0].Names) > 1 {
		return false
	}
	callSel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	resSel, ok := ft.Results.List[0].Type.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	callPkg, ok := callSel.X.(*ast.Ident)
	if !ok {
		return false
	}
	resPkg, ok := resSel.X.(*ast.Ident)
	if !ok {
		return false
	}
	return callPkg.Name == resPkg.Name && callSel.Sel.Name == resSel.Sel.Name
}

func argsMatchParams1to1(call *ast.CallExpr, params []funcParam) bool {
	if len(call.Args) != len(params) {
		return false
	}
	lastIdx := len(params) - 1
	wantEllipsis := params[lastIdx].variadic
	if call.Ellipsis.IsValid() != wantEllipsis {
		return false
	}
	for i, arg := range call.Args {
		id, ok := arg.(*ast.Ident)
		if !ok || id.Name != params[i].name {
			return false
		}
	}
	return true
}
