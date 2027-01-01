package slop_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/slop"
)

func TestBuiltinCodeCategoriesAndIsBuiltin(t *testing.T) {
	got := slop.BuiltinCodeCategories()
	want := []string{
		"duplicate-test-bodies",
		"forwarding-functions",
		"identical-functions",
		"mock-only-tests",
		"skipped-tests",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuiltinCodeCategories() = %v, want %v", got, want)
	}
	for _, cat := range want {
		if !slop.IsBuiltinCategory(cat) {
			t.Errorf("IsBuiltinCategory(%q) = false, want true", cat)
		}
		if !slop.IsBuiltinCategory(strings.ToUpper(cat)) {
			t.Errorf("IsBuiltinCategory(%q) = false, want true", strings.ToUpper(cat))
		}
	}
	if !slop.IsBuiltinCategory("ai-artifact") {
		t.Errorf("IsBuiltinCategory(ai-artifact) = false, want true")
	}
	if slop.IsBuiltinCategory("nonexistent-category") {
		t.Errorf("IsBuiltinCategory(nonexistent-category) = true, want false")
	}
}

func TestScanGoFiles_SkippedTests(t *testing.T) {
	files := map[string][]byte{
		"pkg/a_test.go": []byte(`package pkg

import "testing"

func TestBadSkips(t *testing.T) {
	if true {
		t.Skip()
	}
	if true {
		t.Skip("  ")
	}
	if true {
		t.Skipf("TODO")
	}
	if true {
		t.Skip("wip")
	}
	if true {
		t.SkipNow()
	}
}

func TestUnconditionalSkip(t *testing.T) {
	t.Skip("legitimate-looking reason but unconditional top-level")
}

func TestUnconditionalSubtestSkip(t *testing.T) {
	t.Run("sub", func(t *testing.T) {
		t.Skip("unconditional in subtest")
	})
}

func TestLegitConditionalSkip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if 1 == 2 {
		t.Skipf("requires %s", "docker")
	}
}
`),
	}
	findings, err := slop.ScanGoFiles(files, nil)
	if err != nil {
		t.Fatalf("ScanGoFiles failed: %v", err)
	}
	var skipped []slop.CodeFinding
	for _, f := range findings {
		if f.Category == "skipped-tests" {
			skipped = append(skipped, f)
		}
	}
	// Expect 7: 5 in TestBadSkips (Skip(), Skip("  "), Skipf("TODO"), Skip("wip"), SkipNow()),
	// 1 in TestUnconditionalSkip, 1 in TestUnconditionalSubtestSkip.
	if len(skipped) != 7 {
		t.Fatalf("got %d skipped-tests findings, want 7: %+v", len(skipped), skipped)
	}
}

func TestScanGoFiles_MockOnlyTests(t *testing.T) {
	files := map[string][]byte{
		"pkg/prod.go": []byte(`package pkg

type Service struct{}

func (s *Service) Run() int { return 42 }

func Compute(x int) int { return x + 1 }
`),
		"pkg/prod_test.go": []byte(`package pkg

import (
	"testing"
	"yah/internal/core"
)

type mockRepo struct{ v int }

func (m *mockRepo) Get() int { return m.v }

func helperCallsProd() int {
	return Compute(1)
}

func TestMain(m *testing.M) {
	_ = &mockRepo{}
}

func TestOnlyMock(t *testing.T) {
	m := &mockRepo{v: 7}
	if m.Get() != 7 {
		t.Fatal("bad mock")
	}
}

func TestMockPlusProdDirect(t *testing.T) {
	m := &mockRepo{v: 7}
	if Compute(m.Get()) != 8 {
		t.Fatal("bad")
	}
}

func TestMockPlusProdTransitiveHelper(t *testing.T) {
	_ = &mockRepo{}
	if helperCallsProd() != 2 {
		t.Fatal("bad")
	}
}

type chainedRunner struct{}

func (chainedRunner) Do() int { return 1 }

func helperReturningRunner() chainedRunner {
	_ = Compute(1)
	return chainedRunner{}
}

func TestMockPlusChainedHelperAndImport(t *testing.T) {
	_ = &mockRepo{}
	_ = helperReturningRunner().Do()
	_ = core.NewExecGitRunner().Run
}

func TestMockPlusInternalModuleImport(t *testing.T) {
	_ = &mockRepo{}
	_ = core.BytesDigest([]byte("hi"))
}
`),
	}
	findings, err := slop.ScanGoFiles(files, nil)
	if err != nil {
		t.Fatalf("ScanGoFiles failed: %v", err)
	}
	var mockOnly []slop.CodeFinding
	for _, f := range findings {
		if f.Category == "mock-only-tests" {
			mockOnly = append(mockOnly, f)
		}
	}
	if len(mockOnly) != 1 || mockOnly[0].Symbol != "TestOnlyMock" {
		t.Fatalf("got mock-only-tests = %+v, want only TestOnlyMock", mockOnly)
	}
}

func TestScanGoFiles_DuplicateTestBodies(t *testing.T) {
	files := map[string][]byte{
		"pkg/dup_test.go": []byte(`package pkg

import "testing"

func TestAlpha(t *testing.T) {
	x := 10
	y := x + 20
	if y != 30 {
		t.Fatalf("got %d", y)
	}
}

func TestBeta(t *testing.T) {
	// Different comment and test param name
	x := 10
	y := x + 20
	if y != 30 {
		t.Fatalf("got %d", y)
	}
}

func TestDifferentLiteral(t *testing.T) {
	x := 10
	y := x + 99
	if y != 109 {
		t.Fatalf("got %d", y)
	}
}

func TestSubtests(t *testing.T) {
	t.Run("one", func(sub *testing.T) {
		a := "hello"
		b := a + "!"
		if len(b) == 0 {
			sub.Fatal("empty")
		}
	})
	t.Run("two", func(t *testing.T) {
		a := "hello"
		b := a + "!"
		if len(b) == 0 {
			t.Fatal("empty")
		}
	})
}
`),
	}
	findings, err := slop.ScanGoFiles(files, nil)
	if err != nil {
		t.Fatalf("ScanGoFiles failed: %v", err)
	}
	var dups []slop.CodeFinding
	for _, f := range findings {
		if f.Category == "duplicate-test-bodies" {
			dups = append(dups, f)
		}
	}
	if len(dups) != 2 {
		t.Fatalf("got %d duplicate-test-bodies findings, want 2: %+v", len(dups), dups)
	}
}

func TestScanGoFiles_IdenticalFunctions(t *testing.T) {
	files := map[string][]byte{
		"pkg/funcs.go": []byte(`package pkg

func init() {
	a := 1
	b := 2
	c := a + b
	_ = c
}

func helperOne(a, b int) int {
	x := a * 2
	y := b * 3
	z := x + y
	return z + 1
}

func helperTwo(left, right int) int {
	x := left * 2
	y := right * 3
	z := x + y
	return z + 1
}

func helperDifferentLiteral(left, right int) int {
	x := left * 2
	y := right * 3
	z := x + y
	return z + 2
}
`),
	}
	findings, err := slop.ScanGoFiles(files, nil)
	if err != nil {
		t.Fatalf("ScanGoFiles failed: %v", err)
	}
	var idents []slop.CodeFinding
	for _, f := range findings {
		if f.Category == "identical-functions" {
			idents = append(idents, f)
		}
	}
	if len(idents) != 1 || idents[0].Symbol != "helperTwo" {
		t.Fatalf("got identical-functions = %+v, want only helperTwo", idents)
	}
}

func TestScanGoFiles_ForwardingFunctionsAndSkips(t *testing.T) {
	files := map[string][]byte{
		"pkg/fwd.go": []byte(`package pkg

type MyInt int

type Wrapper struct{ inner *Inner }
type Inner struct{}

func (i *Inner) Do(a int) int { return a }
func (w *Wrapper) Do(a int) int { return w.inner.Do(a) }

func target(a int, b ...string) int { return a + len(b) }
func notify(msg string)             {}

func BadForwardReturn(a int, b ...string) int {
	return target(a, b...)
}

func BadForwardVoid(msg string) {
	notify(msg)
}

func LegitTypeConvBuiltin(x int) MyInt {
	return MyInt(x)
}

func LegitExtraArg(a int) int {
	return target(a, "extra")
}

func LegitAdapter(a, b int) int {
	return target(b)
}
`),
		"pkg/gen.go": []byte(`// Code generated by mockgen. DO NOT EDIT.

package pkg

func GeneratedForward(msg string) {
	notify(msg)
}
`),
		"pkg/vendor/v.go": []byte(`package v

func VendorForward(x int) int {
	return other(x)
}
func other(x int) int { return x }
`),
		"pkg/testdata/td.go": []byte(`package td

func TestdataForward(x int) int {
	return other(x)
}
func other(x int) int { return x }
`),
	}
	findings, err := slop.ScanGoFiles(files, nil)
	if err != nil {
		t.Fatalf("ScanGoFiles failed: %v", err)
	}
	var fwds []slop.CodeFinding
	for _, f := range findings {
		if f.Category == "forwarding-functions" {
			fwds = append(fwds, f)
		}
	}
	if len(fwds) != 2 {
		t.Fatalf("got %d forwarding-functions findings, want 2: %+v", len(fwds), fwds)
	}
	if fwds[0].Symbol != "BadForwardReturn" || fwds[1].Symbol != "BadForwardVoid" {
		t.Fatalf("unexpected forwarding symbols: %+v", fwds)
	}
}

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeTestRepoFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCheckCodeRatchet_GitBehavior(t *testing.T) {
	dir := t.TempDir()
	runGitCmd(t, dir, "init", "-b", "main")
	runGitCmd(t, dir, "config", "user.name", "Test")
	runGitCmd(t, dir, "config", "user.email", "test@example.com")

	writeTestRepoFile(t, dir, "go.mod", "module example.com/test\n\ngo 1.24\n")
	writeTestRepoFile(t, dir, "pkg/a.go", `package pkg

func target(x int) int { return x + 1 }
func ExistingForward(x int) int {
	return target(x)
}
`)
	runGitCmd(t, dir, "add", ".")
	runGitCmd(t, dir, "commit", "-m", "base")
	baseSHA := runGitCmd(t, dir, "rev-parse", "HEAD")

	git := core.NewExecGitRunner()
	ctx := context.Background()

	// 1. Same debt as base -> pass.
	res, err := slop.CheckCodeRatchet(ctx, git, slop.CodeRatchetOptions{
		Root:    dir,
		BaseRef: baseSHA,
	})
	if err != nil || !res.Passed {
		t.Fatalf("expected ratchet pass on unchanged base debt, got passed=%v err=%v", res.Passed, err)
	}

	// 2. Adding a new forwarding function -> fail.
	writeTestRepoFile(t, dir, "pkg/b.go", `package pkg

func NewForward(x int) int {
	return target(x)
}
`)
	res, err = slop.CheckCodeRatchet(ctx, git, slop.CodeRatchetOptions{
		Root:    dir,
		BaseRef: baseSHA,
	})
	if err != nil {
		t.Fatalf("CheckCodeRatchet unexpected error: %v", err)
	}
	if res.Passed || len(res.Violations) == 0 {
		t.Fatalf("expected ratchet fail on new forwarding function, got %+v", res)
	}

	// 3. Tampering with .yah/slop.json to disable forwarding-functions (which was enabled in base) -> blocked.
	_ = os.Remove(filepath.Join(dir, "pkg/b.go"))
	writeTestRepoFile(t, dir, ".yah/slop.json", `{"disable_categories": ["forwarding-functions"]}`+"\n")
	_, err = slop.CheckCodeRatchet(ctx, git, slop.CodeRatchetOptions{
		Root:    dir,
		BaseRef: baseSHA,
	})
	if err == nil || !strings.Contains(err.Error(), "forwarding-functions") {
		t.Fatalf("expected error blocking disabling forwarding-functions, got %v", err)
	}

	// 4. Flag injection via BaseRef or EndRef -> rejected.
	if _, err := slop.CheckCodeRatchet(ctx, git, slop.CodeRatchetOptions{
		Root:    dir,
		BaseRef: "--output=/tmp/evil",
	}); err == nil {
		t.Fatal("expected flag-like BaseRef to be rejected")
	}
	if _, err := slop.CheckCodeRatchet(ctx, git, slop.CodeRatchetOptions{
		Root:    dir,
		BaseRef: baseSHA,
		EndRef:  "--help",
	}); err == nil {
		t.Fatal("expected flag-like EndRef to be rejected")
	}

	// 4. Without BaseRef -> strict 0 ceiling fails on ExistingForward.
	_ = os.RemoveAll(filepath.Join(dir, ".yah"))
	res, err = slop.CheckCodeRatchet(ctx, git, slop.CodeRatchetOptions{
		Root: dir,
	})
	if err != nil {
		t.Fatalf("CheckCodeRatchet without BaseRef unexpected error: %v", err)
	}
	if res.Passed || len(res.Findings) == 0 {
		t.Fatalf("expected strict 0 mode to flag ExistingForward, got %+v", res)
	}
}

func TestScanGoFilesAllowsSelectorTypeConversion(t *testing.T) {
	src := `package sample

import "time"

func toDur(x int64) time.Duration {
	return time.Duration(x)
}

func wrapCall(x int64) time.Duration {
	return time.Unix(x, 0).Sub(time.Unix(0, 0))
}

func forwardOther(x int) int {
	return other.Do(x)
}
`
	findings, err := slop.ScanGoFiles(map[string][]byte{"sample.go": []byte(src)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Symbol == "toDur" && f.Category == "forwarding-functions" {
			t.Fatalf("did not expect selector type conversion toDur to be flagged: %+v", f)
		}
	}
	foundForward := false
	for _, f := range findings {
		if f.Symbol == "forwardOther" && f.Category == "forwarding-functions" {
			foundForward = true
		}
	}
	if !foundForward {
		t.Fatalf("expected forwardOther to be flagged as forwarding-functions, got %+v", findings)
	}
}
