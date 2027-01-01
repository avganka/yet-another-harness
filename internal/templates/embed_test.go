package templates

import (
	"strings"
	"testing"
)

func TestFilesAndPreviousHashesExcludePython(t *testing.T) {
	files, err := Files(true)
	if err != nil {
		t.Fatalf("Files(true) failed: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("expected non-empty embedded template files")
	}
	for rel := range files {
		if strings.HasSuffix(rel, ".py") {
			t.Fatalf("embedded templates must not contain .py file: %s", rel)
		}
	}

	hashes := PreviousHashes()
	if len(hashes) == 0 {
		t.Fatal("expected non-empty PreviousHashes")
	}
	hasMarkdown := false
	for rel, digests := range hashes {
		if strings.HasSuffix(rel, ".py") {
			t.Fatalf("PreviousHashes must not contain .py entry: %s", rel)
		}
		if strings.HasSuffix(rel, ".md") && len(digests) > 0 {
			hasMarkdown = true
		}
	}
	if !hasMarkdown {
		t.Fatal("expected PreviousHashes to preserve historical .md template hashes")
	}
}
