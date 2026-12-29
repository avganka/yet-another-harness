package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/slop"
)

func TestGatesSlopSubcommandsAndValidation(t *testing.T) {
	dir := t.TempDir()
	// Create a local directory named "rules/" to ensure it does not shadow `yah gates slop rules`.
	if err := os.MkdirAll(filepath.Join(dir, "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	rulesFile := filepath.Join(dir, ".yah", "slop.json")
	sample := filepath.Join(dir, "note.md")
	if err := os.WriteFile(sample, []byte("Simple factual note.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dir)

	// `yah gates slop rules` works even when a rules/ directory exists in CWD.
	out := captureStdout(t, func() {
		if code := run([]string{"gates", "slop", "rules"}); code != 0 {
			t.Fatalf("gates slop rules with local rules/ dir exited %d, want 0", code)
		}
	})
	if !strings.Contains(out, "не настроены") {
		t.Fatalf("unexpected rules output: %q", out)
	}

	// Explicit missing/empty --rules and rules --file must fail (not silently return empty rules).
	if code := run([]string{"gates", "slop", "--rules", "", sample}); code != 2 {
		t.Fatalf("expected exit 2 for empty --rules path, got %d", code)
	}
	if code := run([]string{"gates", "slop", "--rules", filepath.Join(dir, "missing.json"), sample}); code != 1 {
		t.Fatalf("expected exit 1 for missing --rules file, got %d", code)
	}
	if code := run([]string{"gates", "slop", "rules", "--file", filepath.Join(dir, "missing.json")}); code != 1 {
		t.Fatalf("expected exit 1 for missing rules --file, got %d", code)
	}

	// Mutually exclusive --rules and --no-project-rules must fail with exit 2.
	if code := run([]string{"gates", "slop", "--rules", rulesFile, "--no-project-rules", sample}); code != 2 {
		t.Fatalf("expected exit 2 for --rules with --no-project-rules, got %d", code)
	}

	// Orphan modifiers, duplicate --ban, legacy --type interface, and unknown categories must be rejected with exit 2.
	for _, badArgs := range [][]string{
		{"gates", "slop", "learn", "--file", rulesFile, "--replace", "x", "--allow", "ok"},
		{"gates", "slop", "learn", "--file", rulesFile, "--type", "ticket", "--allow", "ok"},
		{"gates", "slop", "learn", "--file", rulesFile, "--type", "interface", "--rule", "legacy"},
		{"gates", "slop", "learn", "--file", rulesFile, "--ban", "a", "--ban", "b"},
		{"gates", "slop", "learn", "--file", rulesFile, "--disable", "nonexistent-cat"},
		{"gates", "slop", "learn", "--file", rulesFile, "--enable", "nonexistent-cat"},
	} {
		if code := run(badArgs); code != 2 {
			t.Fatalf("run(%v) exited %d, want 2", badArgs, code)
		}
	}

	// Repeated --allow, --rule, --disable, --enable work in a single call.
	if code := run([]string{
		"gates", "slop", "learn",
		"--file", rulesFile,
		"--allow", "SeamlessAuth",
		"--allow", "RobustDB",
		"--rule", "Правило 1.",
		"--rule", "Правило 2.",
		"--type", "docs",
		"--disable", "emoji-list",
		"--disable", "inline-bold-list",
	}); code != 0 {
		t.Fatalf("repeated learn flags exited %d, want 0", code)
	}
	loaded, err := slop.LoadRules(rulesFile)
	if err != nil {
		t.Fatalf("LoadRules: %v", err)
	}
	if len(loaded.Allow) != 2 || len(loaded.Rules) != 2 || len(loaded.DisableCategories) != 2 {
		t.Fatalf("expected 2 allow, 2 rules, 2 disabled categories, got %+v", loaded)
	}

	// Re-enabling one category leaves the other disabled.
	if code := run([]string{"gates", "slop", "learn", "--file", rulesFile, "--enable", "emoji-list"}); code != 0 {
		t.Fatalf("enable exited %d, want 0", code)
	}
	loaded, err = slop.LoadRules(rulesFile)
	if err != nil {
		t.Fatalf("LoadRules after enable: %v", err)
	}
	if len(loaded.DisableCategories) != 1 || loaded.DisableCategories[0] != "inline-bold-list" {
		t.Fatalf("unexpected disable_categories after enable: %+v", loaded.DisableCategories)
	}
}

func TestGatesSlopLearnAndAutoDiscoveryEndToEnd(t *testing.T) {
	slopDir := t.TempDir()
	learnedRules := filepath.Join(slopDir, ".yah", "slop.json")

	if code := run([]string{
		"gates", "slop", "learn",
		"--file", learnedRules,
		"--ban", "уникальное решение",
		"--replace", "конкретная функция",
		"--allow", "seamless",
		"--rule", "В тикетах: проблема, факты, критерии приёмки.",
		"--type", "ticket",
		"--example-bad", "выступает в качестве кеша",
		"--example-good", "работает как кеш",
	}); code != 0 {
		t.Fatalf("gates slop learn exited %d, want 0", code)
	}
	if code := run([]string{
		"gates", "slop", "learn",
		"--file", learnedRules,
		"--rule", "В боте отвечаем коротко, без канцелярских отбивок.",
		"--type", "public",
	}); code != 0 {
		t.Fatalf("gates slop learn --type public exited %d, want 0", code)
	}
	if code := run([]string{"gates", "slop", "rules", "--file", learnedRules}); code != 0 {
		t.Fatalf("gates slop rules exited %d, want 0", code)
	}

	projectText := filepath.Join(slopDir, "ticket.md")
	if err := os.WriteFile(projectText, []byte("Это **seamless** интеграция, но уникальное решение.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"gates", "slop", projectText}); code != 1 {
		t.Fatalf("gates slop with learned ban exited %d, want 1", code)
	}

	allowedOnly := filepath.Join(slopDir, "allowed.md")
	if err := os.WriteFile(allowedOnly, []byte("Используем `seamless` и seamless-режим.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"gates", "slop", allowedOnly}); code != 0 {
		t.Fatalf("gates slop with learned allow exited %d, want 0", code)
	}
	if code := run([]string{"gates", "slop", "--no-project-rules", allowedOnly}); code != 1 {
		t.Fatalf("gates slop --no-project-rules exited %d, want 1", code)
	}
}
