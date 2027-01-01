package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTokenUsageExtendedFieldsAndMethods(t *testing.T) {
	a := TokenUsage{
		InputTokens:     1000,
		OutputTokens:    400,
		ReasoningTokens: 200,
		Turns:           3,
		UserTurns:       1,
		ToolTurns:       2,
		VisibleChars:    900,
	}
	b := TokenUsage{
		OutputTokens:    300,
		ReasoningTokens: 100,
		Turns:           2,
		UserTurns:       1,
		ToolTurns:       1,
		VisibleChars:    600,
	}
	a.Add(b)

	if a.UserTurns != 2 || a.ToolTurns != 3 || a.VisibleChars != 1500 {
		t.Fatalf("unexpected accumulated fields: %+v", a)
	}
	if got := a.TotalOutput(); got != 1000 {
		t.Fatalf("TotalOutput() = %d, want 1000", got)
	}
	if got := a.OutputPerTurn(); got != 200 {
		t.Fatalf("OutputPerTurn() = %d, want 200", got)
	}
	if got := a.VisibleCharsPerTurn(); got != 300 {
		t.Fatalf("VisibleCharsPerTurn() = %d, want 300", got)
	}

	var zero TokenUsage
	if zero.OutputPerTurn() != 0 || zero.VisibleCharsPerTurn() != 0 {
		t.Fatalf("expected 0 per-turn metrics when Turns == 0")
	}

	raw, err := json.Marshal(TokenUsage{InputTokens: 10, OutputTokens: 5})
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, omitted := range []string{"user_turns", "tool_turns", "visible_chars"} {
		if strings.Contains(s, omitted) {
			t.Fatalf("expected %q to be omitted when zero, got %s", omitted, s)
		}
	}
}

func TestCountDiffLines(t *testing.T) {
	ctx := context.Background()
	git := NewExecGitRunner()
	dir := t.TempDir()

	runGit := func(args ...string) string {
		t.Helper()
		out, err := git.Run(ctx, dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}

	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")

	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc a() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")
	baseSHA := runGit("rev-parse", "HEAD")

	// Modify main.go (+3/-1 = 4 lines), add docs/features/demo/spec.md (excluded), add binary.bin (ignored).
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc a() {\n\tprintln(1)\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	featDir := filepath.Join(dir, "docs", "features", "demo")
	if err := os.MkdirAll(featDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(featDir, "spec.md"), []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{0x00, 0x01, 0x02, 0xff}, 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "feat")
	endSHA := runGit("rev-parse", "HEAD")

	got, err := CountDiffLines(ctx, git, dir, baseSHA, endSHA, "docs/features/demo/")
	if err != nil {
		t.Fatalf("CountDiffLines: %v", err)
	}
	if got != 4 {
		t.Fatalf("CountDiffLines = %d, want 4", got)
	}
}
