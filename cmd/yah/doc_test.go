package main

import (
	"strings"
	"testing"
	"yah/internal/templates"
)

func TestEmbeddedDoc(t *testing.T) {
	for name, file := range map[string]string{"orchestrator": "role-orchestrator", "roles": "roles"} {
		var out strings.Builder
		want, _ := templates.ReadDoc("docs/agent-workflow/" + file + ".md")
		if err := cmdDoc([]string{name}, &out); err != nil || out.String() != want || want == "" {
			t.Fatal(name, err)
		}
	}

	// 1-segment skill lookup and optional .md suffix.
	for _, arg := range []string{"ui-design", "ui-design.md", "backend-safety"} {
		var out strings.Builder
		want, _ := templates.ReadDoc(".agents/skills/" + strings.TrimSuffix(arg, ".md") + "/SKILL.md")
		if err := cmdDoc([]string{arg}, &out); err != nil || out.String() != want || want == "" {
			t.Fatalf("%s: err=%v len=%d", arg, err, out.Len())
		}
	}

	// 2-segment reference & pack lookup.
	for arg, rel := range map[string]string{
		"packs/backend":               "docs/agent-workflow/packs/backend.md",
		"packs/backend.md":            "docs/agent-workflow/packs/backend.md",
		"backend-safety/db-migration": "internal_ref_backend",
		"ui-design/signs":             "internal_ref_ui",
	} {
		var out strings.Builder
		wantRel := rel
		if rel == "internal_ref_backend" {
			wantRel = ".agents/skills/backend-safety/references/db-migration.md"
		} else if rel == "internal_ref_ui" {
			wantRel = ".agents/skills/ui-design/references/signs.md"
		}
		want, _ := templates.ReadDoc(wantRel)
		if err := cmdDoc([]string{arg}, &out); err != nil || out.String() != want || want == "" {
			t.Fatalf("%s: err=%v len=%d", arg, err, out.Len())
		}
	}

	// Reject path traversal and invalid paths.
	for _, bad := range []string{"", ".", "..", "../roles", "a/b/c", `a\b`, "/roles", "roles/", "a//b", "ui-design/.."} {
		var out strings.Builder
		if err := cmdDoc([]string{bad}, &out); err == nil {
			t.Fatalf("expected error for invalid doc path %q", bad)
		}
	}
}
