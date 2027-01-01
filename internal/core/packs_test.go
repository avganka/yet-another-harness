package core

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizePacks(t *testing.T) {
	got, err := NormalizePacks([]string{"Frontend, backend", "backend", "iOS"}, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"backend", "frontend", "ios"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	if _, err := NormalizePacks([]string{"auto"}, false); err == nil {
		t.Fatal("expected error when allowAuto=false")
	}
	autoPacks, err := NormalizePacks([]string{"AUTO"}, true)
	if err != nil || !IsAutoPacks(autoPacks) {
		t.Fatalf("expected auto pack, got %v err=%v", autoPacks, err)
	}
	if _, err := NormalizePacks([]string{"auto", "backend"}, true); err == nil {
		t.Fatal("expected error when mixing auto with concrete packs")
	}
	if _, err := NormalizePacks([]string{"../bad"}, false); err == nil {
		t.Fatal("expected error for invalid pack name")
	}
}

func TestLoadGateConfigPacks(t *testing.T) {
	t.Run("explicit empty disables auto", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"packs":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadGateConfig(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.HasPacks || len(cfg.Packs) != 0 {
			t.Fatalf("expected HasPacks=true with empty slice, got HasPacks=%v Packs=%v", cfg.HasPacks, cfg.Packs)
		}
	})

	t.Run("sorted explicit packs", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"packs":["frontend","backend","backend"]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadGateConfig(dir)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"backend", "frontend"}
		if !cfg.HasPacks || !reflect.DeepEqual(cfg.Packs, want) {
			t.Fatalf("got HasPacks=%v Packs=%v, want %v", cfg.HasPacks, cfg.Packs, want)
		}
	})

	t.Run("invalid auto mix fails", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".yah.json"), []byte(`{"packs":["auto","devops"]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadGateConfig(dir); err == nil {
			t.Fatal("expected error for auto mixed with devops")
		}
	})
}

func TestExtractPackSection(t *testing.T) {
	doc := "# Пак: backend\n\nПрименяй к серверу.\n\n## Planner\n- plan 1\n- plan 2\n\n## Builder\n- build 1\n\n## Reviewer\n- review 1\n"
	if got := ExtractPackSection(doc, "planner"); got != "- plan 1\n- plan 2" {
		t.Fatalf("planner section mismatch: %q", got)
	}
	if got := ExtractPackSection(doc, "builder"); got != "- build 1" {
		t.Fatalf("builder section mismatch: %q", got)
	}
	if got := ExtractPackSection(doc, "reviewer"); got != "- review 1" {
		t.Fatalf("reviewer section mismatch: %q", got)
	}
	if got := ExtractPackSection(doc, "researcher"); got != "" {
		t.Fatalf("expected empty researcher section, got %q", got)
	}
}

func TestRememberPacks(t *testing.T) {
	dir := t.TempDir()
	git := NewExecGitRunner()
	ctx := context.Background()
	if _, err := git.Run(ctx, dir, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	store := NewFileStateStore(git)
	if err := RememberPacks(ctx, store, dir, "demo", []string{"frontend,backend"}); err != nil {
		t.Fatal(err)
	}
	if err := RememberPacks(ctx, store, dir, "demo", []string{"devops"}); err != nil {
		t.Fatal(err)
	}
	stPath, err := store.StatePath(ctx, dir, "demo")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Load(stPath)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"backend", "devops", "frontend"}
	if !reflect.DeepEqual(st.Packs, want) {
		t.Fatalf("got persisted packs %v, want %v", st.Packs, want)
	}
	if strings.TrimSpace(st.Stage) != "new" {
		t.Fatalf("unexpected stage %q", st.Stage)
	}
}

func TestPackSkillMapping(t *testing.T) {
	cases := []struct {
		pack   string
		want   string
		wantOK bool
	}{
		{"backend", "backend-safety", true},
		{"  Frontend ", "ui-design", true},
		{"ios", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := PackSkill(tc.pack)
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("PackSkill(%q) = (%q, %v), want (%q, %v)", tc.pack, got, ok, tc.want, tc.wantOK)
		}
	}
}
