package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"yah/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunWithIsolatedHome(m))
}

func fixedNow() time.Time {
	return time.Date(2027, 1, 2, 15, 4, 5, 0, time.UTC)
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHelpAndUnknownCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--help"}, &stdout, &stderr, fixedNow); code != 0 {
		t.Fatalf("expected 0 for --help, got %d (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "build") || !strings.Contains(stdout.String(), "validate") || !strings.Contains(stdout.String(), "verify") {
		t.Fatalf("unexpected help output: %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"unknown"}, &stdout, &stderr, fixedNow); code == 0 {
		t.Fatalf("expected non-zero for unknown subcommand")
	}
}

func TestValidateSuccessAndErrors(t *testing.T) {
	baseChangelog := `# Changelog

## [Unreleased]

<!-- Не редактируй вручную: добавляй фрагмент в .changes/unreleased/<slug>.md -->

## [0.3.1] - 2026-12-30

### Добавлено

- Старая запись.

[Unreleased]: https://github.com/avganka/yet-another-harness/compare/v0.3.1...HEAD
[0.3.1]: https://github.com/avganka/yet-another-harness/compare/v0.3.0...v0.3.1
`

	t.Run("empty dir with gitkeep only", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "CHANGELOG.md"), baseChangelog)
		writeTestFile(t, filepath.Join(dir, ".changes/unreleased/.gitkeep"), "")

		var stdout, stderr bytes.Buffer
		if code := run([]string{"validate", "--dir", dir}, &stdout, &stderr, fixedNow); code != 0 {
			t.Fatalf("expected 0, got %d: %s", code, stderr.String())
		}
	})

	t.Run("valid fragment with multiline and nested lists", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "CHANGELOG.md"), baseChangelog)
		writeTestFile(t, filepath.Join(dir, ".changes/unreleased/feat-a.md"), `<!-- comment -->
### Добавлено

- Первая фича:
  - подпункт 1
  - подпункт 2

### Исправлено

- Баг исправлен.
`)
		var stdout, stderr bytes.Buffer
		if code := run([]string{"validate", "--dir", dir}, &stdout, &stderr, fixedNow); code != 0 {
			t.Fatalf("expected 0, got %d: %s", code, stderr.String())
		}
	})

	invalidCases := []struct {
		name      string
		changelog string
		files     map[string]string
		wantErr   string
	}{
		{
			name: "manual entry in unreleased",
			changelog: strings.Replace(baseChangelog, "<!-- Не редактируй вручную: добавляй фрагмент в .changes/unreleased/<slug>.md -->", "### Добавлено\n\n- Ручная запись", 1),
			files:     map[string]string{".changes/unreleased/.gitkeep": ""},
			wantErr:   "Unreleased",
		},
		{
			name:      "non-md file in unreleased",
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/note.txt": "hello"},
			wantErr:   ".md",
		},
		{
			name:      "unknown category",
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/bad.md": "### Прочее\n\n- Что-то\n"},
			wantErr:   "категори",
		},
		{
			name:      "duplicate category",
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/dup.md": "### Добавлено\n\n- Раз\n\n### Добавлено\n\n- Два\n"},
			wantErr:   "повтор",
		},
		{
			name:      "empty category",
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/emptycat.md": "### Добавлено\n\n### Исправлено\n\n- Фикс\n"},
			wantErr:   "пуст",
		},
		{
			name:      "text outside category",
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/outside.md": "Просто текст\n### Добавлено\n\n- Фича\n"},
			wantErr:   "вне категории",
		},
		{
			name:      "empty fragment file",
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/empty.md": "   \n<!-- only comment -->\n"},
			wantErr:   "категори",
		},
		{
			name:      "space in filename",
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/bad name.md": "### Добавлено\n\n- Фича\n"},
			wantErr:   "пробел",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, "CHANGELOG.md"), tc.changelog)
			for rel, body := range tc.files {
				writeTestFile(t, filepath.Join(dir, rel), body)
			}
			var stdout, stderr bytes.Buffer
			if code := run([]string{"validate", "--dir", dir}, &stdout, &stderr, fixedNow); code == 0 {
				t.Fatalf("expected non-zero exit code for %s", tc.name)
			}
			if !strings.Contains(strings.ToLower(stderr.String()), strings.ToLower(tc.wantErr)) {
				t.Fatalf("expected stderr to contain %q, got %q", tc.wantErr, stderr.String())
			}
		})
	}
}

func TestBuildSuccessAndErrors(t *testing.T) {
	baseChangelog := `# Changelog

## [Unreleased]

<!-- Не редактируй вручную: добавляй фрагмент в .changes/unreleased/<slug>.md -->

## [0.3.1] - 2026-12-30

### Добавлено

- Старая фича.

[Unreleased]: https://github.com/avganka/yet-another-harness/compare/v0.3.1...HEAD
[0.3.1]: https://github.com/avganka/yet-another-harness/compare/v0.3.0...v0.3.1
`

	t.Run("build merges deterministically and preserves history and gitkeep", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "CHANGELOG.md"), baseChangelog)
		writeTestFile(t, filepath.Join(dir, ".changes/unreleased/.gitkeep"), "")
		writeTestFile(t, filepath.Join(dir, ".changes/unreleased/02-beta.md"), `### Исправлено

- Фикс B.

### Добавлено

- Фича B:
  - деталь B
`)
		writeTestFile(t, filepath.Join(dir, ".changes/unreleased/01-alpha.md"), `### Удалено

- Удаление A.

### Добавлено

- Фича A.

### Изменено

- Изменение A.
`)

		var stdout, stderr bytes.Buffer
		if code := run([]string{"build", "v0.4.0", "--date", "2027-01-05", "--dir", dir}, &stdout, &stderr, fixedNow); code != 0 {
			t.Fatalf("expected 0, got %d: %s", code, stderr.String())
		}

		gotBytes, err := os.ReadFile(filepath.Join(dir, "CHANGELOG.md"))
		if err != nil {
			t.Fatal(err)
		}
		got := string(gotBytes)

		want := `# Changelog

## [Unreleased]

<!-- Не редактируй вручную: добавляй фрагмент в .changes/unreleased/<slug>.md -->

## [0.4.0] - 2027-01-05

### Добавлено

- Фича A.
- Фича B:
  - деталь B

### Изменено

- Изменение A.

### Удалено

- Удаление A.

### Исправлено

- Фикс B.

## [0.3.1] - 2026-12-30

### Добавлено

- Старая фича.

[Unreleased]: https://github.com/avganka/yet-another-harness/compare/v0.4.0...HEAD
[0.4.0]: https://github.com/avganka/yet-another-harness/compare/v0.3.1...v0.4.0
[0.3.1]: https://github.com/avganka/yet-another-harness/compare/v0.3.0...v0.3.1
`
		if got != want {
			t.Fatalf("CHANGELOG mismatch:\ngot:\n%s\nwant:\n%s", got, want)
		}

		if _, err := os.Stat(filepath.Join(dir, ".changes/unreleased/.gitkeep")); err != nil {
			t.Fatalf(".gitkeep must be preserved: %v", err)
		}
		for _, removed := range []string{"01-alpha.md", "02-beta.md"} {
			if _, err := os.Stat(filepath.Join(dir, ".changes/unreleased", removed)); !os.IsNotExist(err) {
				t.Fatalf("expected %s to be deleted after build", removed)
			}
		}

		// verify must pass immediately after build
		stdout.Reset()
		stderr.Reset()
		if code := run([]string{"verify", "v0.4.0", "--dir", dir}, &stdout, &stderr, fixedNow); code != 0 {
			t.Fatalf("verify after build failed (%d): %s", code, stderr.String())
		}
	})

	errCases := []struct {
		name      string
		args      []string
		changelog string
		files     map[string]string
	}{
		{
			name:      "rc version rejected",
			args:      []string{"build", "v0.4.0-rc.1"},
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/a.md": "### Добавлено\n\n- Фича.\n"},
		},
		{
			name:      "invalid date rejected",
			args:      []string{"build", "0.4.0", "--date", "2027-13-40"},
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/a.md": "### Добавлено\n\n- Фича.\n"},
		},
		{
			name:      "no fragments rejected",
			args:      []string{"build", "0.4.0"},
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/.gitkeep": ""},
		},
		{
			name:      "duplicate version rejected",
			args:      []string{"build", "0.3.1"},
			changelog: baseChangelog,
			files:     map[string]string{".changes/unreleased/a.md": "### Добавлено\n\n- Фича.\n"},
		},
		{
			name:      "missing compare link rejected",
			args:      []string{"build", "0.4.0"},
			changelog: strings.Replace(baseChangelog, "[Unreleased]: https://github.com/avganka/yet-another-harness/compare/v0.3.1...HEAD\n", "", 1),
			files:     map[string]string{".changes/unreleased/a.md": "### Добавлено\n\n- Фича.\n"},
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, "CHANGELOG.md"), tc.changelog)
			for rel, body := range tc.files {
				writeTestFile(t, filepath.Join(dir, rel), body)
			}
			args := append(append([]string{}, tc.args...), "--dir", dir)
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr, fixedNow); code == 0 {
				t.Fatalf("expected non-zero exit code for %s", tc.name)
			}
			got, err := os.ReadFile(filepath.Join(dir, "CHANGELOG.md"))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.changelog {
				t.Fatalf("CHANGELOG.md was modified on error in %s", tc.name)
			}
			for rel := range tc.files {
				if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
					t.Fatalf("file %s was deleted on error in %s: %v", rel, tc.name, err)
				}
			}
		})
	}
}

func TestVerifyCases(t *testing.T) {
	validChangelog := `# Changelog

## [Unreleased]

<!-- hint -->

## [0.4.0] - 2027-01-05

### Добавлено

- Фича.

[Unreleased]: https://github.com/avganka/yet-another-harness/compare/v0.4.0...HEAD
[0.4.0]: https://github.com/avganka/yet-another-harness/compare/v0.3.1...v0.4.0
`

	t.Run("passes without .changes/unreleased dir", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "CHANGELOG.md"), validChangelog)
		var stdout, stderr bytes.Buffer
		if code := run([]string{"verify", "0.4.0", "--dir", dir}, &stdout, &stderr, fixedNow); code != 0 {
			t.Fatalf("expected 0, got %d: %s", code, stderr.String())
		}
	})

	t.Run("fails when uncollected fragment exists", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "CHANGELOG.md"), validChangelog)
		writeTestFile(t, filepath.Join(dir, ".changes/unreleased/leftover.md"), "### Добавлено\n\n- Лишнее.\n")
		var stdout, stderr bytes.Buffer
		if code := run([]string{"verify", "v0.4.0", "--dir", dir}, &stdout, &stderr, fixedNow); code == 0 {
			t.Fatalf("expected non-zero when uncollected fragment exists")
		}
	})

	t.Run("fails when version section is empty", func(t *testing.T) {
		dir := t.TempDir()
		emptySec := strings.Replace(validChangelog, "### Добавлено\n\n- Фича.", "<!-- empty -->", 1)
		writeTestFile(t, filepath.Join(dir, "CHANGELOG.md"), emptySec)
		var stdout, stderr bytes.Buffer
		if code := run([]string{"verify", "v0.4.0", "--dir", dir}, &stdout, &stderr, fixedNow); code == 0 {
			t.Fatalf("expected non-zero when version section is empty")
		}
	})

	t.Run("fails on rc tag", func(t *testing.T) {
		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "CHANGELOG.md"), validChangelog)
		var stdout, stderr bytes.Buffer
		if code := run([]string{"verify", "v0.4.0-rc.1", "--dir", dir}, &stdout, &stderr, fixedNow); code == 0 {
			t.Fatalf("expected non-zero on rc tag")
		}
	})
}

func TestValidateRealRepository(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", ".."))
	var stdout, stderr bytes.Buffer
	if code := run([]string{"validate", "--dir", repoRoot}, &stdout, &stderr, fixedNow); code != 0 {
		t.Fatalf("repository changelog validate failed (%d): %s", code, stderr.String())
	}
}

func TestParseFragmentAndSemVerFixes(t *testing.T) {
	if _, err := normalizeSemVer("0.+4.0"); err == nil {
		t.Fatal("expected normalizeSemVer to reject '+4'")
	}
	if _, err := parseFragment("bad.md", "### Добавлено\n\n- ok\n<!-- unclosed\n"); err == nil {
		t.Fatal("expected parseFragment to reject unclosed HTML comment")
	}
	cats, err := parseFragment("ok.md", "### Добавлено\n\n- item\n  # indented hash comment\n")
	if err != nil {
		t.Fatalf("expected indented '#' continuation to succeed, got: %v", err)
	}
	if len(cats["Добавлено"]) != 2 {
		t.Fatalf("expected 2 lines in Добавлено, got %d", len(cats["Добавлено"]))
	}
}
