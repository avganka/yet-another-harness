package core

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestEnsureIgnoreLinesIdempotentAndEquivalent(t *testing.T) {
	dir := t.TempDir()
	ignorePath := filepath.Join(dir, "info", "exclude")

	// Creates parent dirs and file when missing.
	added, err := EnsureIgnoreLines(ignorePath, ResearchGitignoreEntry)
	if err != nil {
		t.Fatalf("EnsureIgnoreLines create: %v", err)
	}
	if !reflect.DeepEqual(added, []string{ResearchGitignoreEntry}) {
		t.Fatalf("added = %v, want [%s]", added, ResearchGitignoreEntry)
	}

	// Second call is a no-op.
	added2, err := EnsureIgnoreLines(ignorePath, ResearchGitignoreEntry)
	if err != nil {
		t.Fatalf("EnsureIgnoreLines second: %v", err)
	}
	if len(added2) != 0 {
		t.Fatalf("expected no added lines on second call, got %v", added2)
	}

	// Equivalent variants do not duplicate.
	for _, variant := range []string{".yah/research/", "/.yah/research/", ".yah/research", "/.yah/research"} {
		variantFile := filepath.Join(dir, "variant.gitignore")
		initial := "# keep comment\n" + variant + "\n"
		if err := os.WriteFile(variantFile, []byte(initial), 0o644); err != nil {
			t.Fatal(err)
		}
		missing, err := MissingIgnoreLines(variantFile, ResearchGitignoreEntry)
		if err != nil {
			t.Fatalf("MissingIgnoreLines(%q): %v", variant, err)
		}
		if len(missing) != 0 {
			t.Fatalf("MissingIgnoreLines(%q) = %v, want empty", variant, missing)
		}
		addedV, err := EnsureIgnoreLines(variantFile, ResearchGitignoreEntry)
		if err != nil {
			t.Fatalf("EnsureIgnoreLines(%q): %v", variant, err)
		}
		if len(addedV) != 0 {
			t.Fatalf("EnsureIgnoreLines(%q) = %v, want empty", variant, addedV)
		}
		got, err := os.ReadFile(variantFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != initial {
			t.Fatalf("file modified for %q: got %q want %q", variant, string(got), initial)
		}
	}
}
