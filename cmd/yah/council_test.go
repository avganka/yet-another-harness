package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/council"
)

func TestCouncilCmdSlugDryRunJSONAndOut(t *testing.T) {
	dir := t.TempDir()
	featDir := filepath.Join(dir, "docs", "features", "cache-layer")
	if err := os.MkdirAll(featDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(featDir, "spec.md"), []byte("# Spec\nДобавить кэш в памяти.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	outFile := filepath.Join(dir, "out", "council.json")
	err := runCouncilCmd(
		context.Background(),
		[]string{"--dir", dir, "--slug", "cache-layer", "--members", "claude@critic,codex@minimalist", "--dry-run", "--json", "--out", outFile},
		strings.NewReader(""),
		&stdout,
		&stderr,
		nil,
		func(bin string) (string, error) { return "/bin/" + bin, nil },
	)
	if err != nil {
		t.Fatalf("runCouncilCmd failed: %v", err)
	}
	if !strings.Contains(stdout.String(), outFile) {
		t.Fatalf("expected saved path notice in stdout, got: %s", stdout.String())
	}

	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("expected output file %s: %v", outFile, err)
	}
	var report council.Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, string(data))
	}
	if !report.DryRun || len(report.Results) != 2 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if !strings.Contains(report.Results[0].Prompt, "Добавить кэш в памяти.") {
		t.Fatalf("expected spec.md content in prompt, got:\n%s", report.Results[0].Prompt)
	}
}

func TestCouncilCmdStdinAndMockExecution(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	mockExec := func(_ context.Context, _, bin string, _ []string, _ string) (string, string, error) {
		if bin == "claude" {
			return `{"result":"Вердикт: пересмотреть\nГлавные возражения:\n- Не нужен отдельный брокер."}`, "", nil
		}
		return `{"type":"item.completed","item":{"type":"agent_message","text":"Вердикт: отклонить\nАльтернатива:\n- Прямой вызов."}}`, "", nil
	}
	err := runCouncilCmd(
		context.Background(),
		[]string{"--dir", dir, "--members", "claude@critic,codex@minimalist"},
		strings.NewReader("Задача: очередь писем.\nКандидат: Kafka."),
		&stdout,
		&stderr,
		mockExec,
		func(bin string) (string, error) { return "/bin/" + bin, nil },
	)
	if err != nil {
		t.Fatalf("runCouncilCmd failed: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "пересмотреть") || !strings.Contains(out, "отклонить") || !strings.Contains(out, "Не нужен отдельный брокер") {
		t.Fatalf("unexpected markdown output:\n%s", out)
	}
}

func TestCouncilCmdErrorsOnMissingInputAndBadFlags(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer

	err := runCouncilCmd(context.Background(), []string{"--dir", dir}, strings.NewReader("   "), &stdout, &stderr, nil, nil)
	var ec exitCodeError
	if !errors.As(err, &ec) || ec.code != 2 {
		t.Fatalf("expected exit code 2 on empty input, got: %v", err)
	}

	err = runCouncilCmd(context.Background(), []string{"--dir", dir, "--members", "badcli"}, strings.NewReader("text"), &stdout, &stderr, nil, nil)
	if !errors.As(err, &ec) || ec.code != 2 {
		t.Fatalf("expected exit code 2 on bad --members, got: %v", err)
	}

	err = runCouncilCmd(context.Background(), []string{"--dir", dir, "--members", ""}, strings.NewReader("text"), &stdout, &stderr, nil, nil)
	if !errors.As(err, &ec) || ec.code != 2 {
		t.Fatalf("expected exit code 2 on empty --members, got: %v", err)
	}
}

func TestCouncilCmdDirTakesPrecedenceForRelativeFile(t *testing.T) {
	cwdDir := t.TempDir()
	otherDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwdDir, "note.md"), []byte("FROM_CWD"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherDir, "note.md"), []byte("FROM_OTHER_DIR"), 0o644); err != nil {
		t.Fatal(err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(cwdDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	var stdout, stderr bytes.Buffer
	if err := runCouncilCmd(
		context.Background(),
		[]string{"--dir", otherDir, "--file", "note.md", "--members", "claude@critic", "--dry-run"},
		strings.NewReader(""),
		&stdout,
		&stderr,
		nil,
		func(bin string) (string, error) { return "/bin/" + bin, nil },
	); err != nil {
		t.Fatalf("runCouncilCmd failed: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "FROM_OTHER_DIR") || strings.Contains(out, "FROM_CWD") {
		t.Fatalf("expected --file relative path to prefer --dir over CWD, got:\n%s", out)
	}
}
