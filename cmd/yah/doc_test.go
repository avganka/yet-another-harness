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
}
