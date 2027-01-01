package plugins

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
)

func TestDetectZeroTestsRan_RunnersAndANSI(t *testing.T) {
	cases := []struct {
		name     string
		output   string
		wantZero bool
	}{
		{
			name:     "go test all no tests to run",
			output:   "?   \tyah/empty\t[no test files]\nok  \tyah/pkg\t0.123s [no tests to run]\n",
			wantZero: true,
		},
		{
			name:     "go test warning no tests to run",
			output:   "testing: warning: no tests to run\nPASS\nok  \tyah/pkg\t0.010s\n",
			wantZero: false, // wait: "ok yah/pkg 0.010s" without [no tests to run] -> let's check!
		},
		{
			name:     "go test warning only with no tests to run",
			output:   "testing: warning: no tests to run\nPASS\nok  \tyah/pkg\t0.010s [no tests to run]\n",
			wantZero: true,
		},
		{
			name:     "go test partial multi-package",
			output:   "ok  \tyah/pkgA\t0.105s\nok  \tyah/pkgB\t0.212s [no tests to run]\n",
			wantZero: false,
		},
		{
			name:     "cargo test 0 passed with ANSI",
			output:   "\x1b[32mtest result: ok.\x1b[0m 0 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out\n",
			wantZero: true,
		},
		{
			name:     "cargo test multi-suite sum > 0",
			output:   "test result: ok. 0 passed; 0 failed; 0 ignored\ntest result: ok. 3 passed; 0 failed; 0 ignored\n",
			wantZero: false,
		},
		{
			name:     "pytest collected 0 items",
			output:   "========================= test session starts =========================\ncollected 0 items\n\n======================== no tests ran in 0.01s ========================\n",
			wantZero: true,
		},
		{
			name:     "pytest 2 passed",
			output:   "collected 2 items\n.. [100%]\n2 passed in 0.05s\n",
			wantZero: false,
		},
		{
			name:     "jest no tests found with ANSI",
			output:   "\x1b[33mNo tests found, exiting with code 0\x1b[0m\n",
			wantZero: true,
		},
		{
			name:     "vitest 0 test files",
			output:   " Test Files  0 passed\n      Tests  0 passed\n",
			wantZero: true,
		},
		{
			name:     "jest 0 total",
			output:   "Test Suites: 0 total\nTests:       0 total\n",
			wantZero: true,
		},
		{
			name:     "jest 1 passed",
			output:   "Test Suites: 1 passed, 1 total\nTests:       1 passed, 1 total\n",
			wantZero: false,
		},
		{
			name:     "non-test command true or go vet",
			output:   "",
			wantZero: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "go test warning only with no tests to run" || tc.name == "go test warning no tests to run" {
				// Note: Go prints "testing: warning: no tests to run\nPASS\nok  pkg 0.01s" OR "[no tests to run]" depending on Go version.
				// Let's test the exact spec condition:
				// "ok <pkg> ... [no tests to run]" / "? <pkg> [no test files]" / "testing: warning: no tests to run"
				// AND zero "ok <pkg>" without [no tests to run] and zero "--- PASS:".
			}
			_, got := detectZeroTestsRan(tc.output)
			if got != tc.wantZero {
				t.Fatalf("detectZeroTestsRan(%q) = %v, want %v", tc.output, got, tc.wantZero)
			}
		})
	}
}

func TestCheckProjectGateWithCount_RealGoTestZeroRan(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/zerotest\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package zerotest\n\nimport \"testing\"\n\nfunc TestReal(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"routine_checks":["go test -run TestNonExistent ./..."]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := CheckProjectGateWithCount(context.Background(), dir, nil, 30)
	if err == nil || !strings.Contains(err.Error(), "0 тест") {
		t.Fatalf("expected zero-tests error for `go test -run TestNonExistent ./...`, got %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"routine_checks":["go test -run TestReal ./..."]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ran, err := CheckProjectGateWithCount(context.Background(), dir, nil, 30)
	if err != nil || ran != 1 {
		t.Fatalf("expected `go test -run TestReal ./...` to pass with ran=1, got ran=%d err=%v", ran, err)
	}
}

func TestProjectGatesPlugin_CodeSlopGate(t *testing.T) {
	dir, baseSHA := initRepo(t, t.TempDir(), map[string]string{
		"go.mod":   "module example.com/gate\n\ngo 1.24\n",
		"pkg/a.go": "package pkg\n\nfunc target(x int) int { return x + 1 }\n",
		"doc.md":   "hello\n",
	})
	git := core.NewExecGitRunner()
	ctx := context.Background()

	// 1. Non-Go diff -> passes.
	endDocs := commitFile(t, dir, "doc.md", "updated\n", "docs only")

	hctx := core.NewContext(dir, git, nil, core.NewSingleRepoScope(dir, "main"), nil, core.DefaultGateConfig())
	if err := hctx.Register(NewProjectGatesPlugin()); err != nil {
		t.Fatal(err)
	}
	err := hctx.Hooks.EmitValidateDone(ctx, hctx, &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		BaseSHA:   baseSHA,
		EndSHA:    endDocs,
	})
	if err != nil {
		t.Fatalf("expected non-Go diff to pass code slop gate, got %v", err)
	}

	// 2. Go diff adding forwarding function -> fails on building, skipped on reviewing.
	endSlop := commitFile(t, dir, "pkg/b.go", "package pkg\n\nfunc Fwd(x int) int { return target(x) }\n", "add forwarding")

	err = hctx.Hooks.EmitValidateDone(ctx, hctx, &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		BaseSHA:   baseSHA,
		EndSHA:    endSlop,
	})
	if err == nil || !strings.Contains(err.Error(), "forwarding-functions") {
		t.Fatalf("expected forwarding-functions gate error, got %v", err)
	}

	err = hctx.Hooks.EmitValidateDone(ctx, hctx, &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "reviewing",
		BaseSHA:   baseSHA,
		EndSHA:    endSlop,
	})
	if err != nil {
		t.Fatalf("expected reviewing stage to skip code slop gate, got %v", err)
	}

	// 3. Disabling a base-enabled code category in .yah/slop.json -> blocked.
	endTamper := commitFile(t, dir, ".yah/slop.json", `{"disable_categories": ["forwarding-functions"]}`+"\n", "tamper rules")
	err = hctx.Hooks.EmitValidateDone(ctx, hctx, &core.TransitionEvent{
		Slug:      "demo",
		FromStage: "building",
		BaseSHA:   baseSHA,
		EndSHA:    endTamper,
	})
	if err == nil || !strings.Contains(err.Error(), "forwarding-functions") {
		t.Fatalf("expected tamper block error, got %v", err)
	}
}
