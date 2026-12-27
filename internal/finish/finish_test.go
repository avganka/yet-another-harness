package finish_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/finish"
)

func setupAcceptedFeature(t *testing.T) (mainDir, wtDir, baseSHA, endSHA string, state *core.FlowState, hctx *core.Context) {
	t.Helper()
	base := t.TempDir()
	mainDir = filepath.Join(base, "main")
	wtDir = filepath.Join(base, "wt")
	_ = os.MkdirAll(mainDir, 0o755)
	git := core.NewExecGitRunner()
	ctx := context.Background()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		if _, err := git.Run(ctx, mainDir, args...); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(mainDir, "app.go"), []byte("package app\n"), 0o644)
	_, _ = git.Run(ctx, mainDir, "add", ".")
	_, _ = git.Run(ctx, mainDir, "commit", "-m", "init")
	baseSHA, _ = git.Run(ctx, mainDir, "rev-parse", "HEAD")

	_, err := git.Run(ctx, mainDir, "worktree", "add", "-b", "feature/demo", wtDir, baseSHA)
	if err != nil {
		t.Fatal(err)
	}
	mainDir = core.ResolveClean(mainDir)
	wtDir = core.ResolveClean(wtDir)

	_ = os.WriteFile(filepath.Join(wtDir, "feat.go"), []byte("package app\nfunc F() {}\n"), 0o644)
	_, _ = git.Run(ctx, wtDir, "add", "feat.go")
	_, _ = git.Run(ctx, wtDir, "commit", "-m", "feat")
	endSHA, _ = git.Run(ctx, wtDir, "rev-parse", "HEAD")

	featDir := filepath.Join(wtDir, "docs/features/demo")
	_ = os.MkdirAll(featDir, 0o755)
	spec := "# Spec\n- Ревизия — 1\n- Состояние — согласована\n\n## Критерии приёмки\n- ok\n"
	analysis := "# Analysis\n- Базовый SHA всей фичи — " + baseSHA + "\n"
	impl := "# Impl\n- Ревизия spec.md — 1\n- Состояние — готова к ревью\n- Базовый SHA всей фичи — " + baseSHA + "\n- Итоговый SHA кода — " + endSHA + "\n"
	review := "# Review\n- Ревизия spec.md — 1\n- Базовый SHA всей фичи — " + baseSHA + "\n- Итоговый SHA кода — " + endSHA + "\n- Вердикт — принято\n"
	summary := "# Summary\nDone\n"

	_ = os.WriteFile(filepath.Join(featDir, "spec.md"), []byte(spec), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "analysis.md"), []byte(analysis), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "implementation.md"), []byte(impl), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "review.md"), []byte(review), 0o644)
	_ = os.WriteFile(filepath.Join(featDir, "summary.md"), []byte(summary), 0o644)

	state = &core.FlowState{
		Stage:          "accepted",
		Rev:            "1",
		Spec:           core.BytesDigest([]byte(spec)),
		Implementation: core.BytesDigest([]byte(impl)),
		Report:         core.BytesDigest([]byte(review)),
		End:            endSHA,
	}
	hctx = core.NewContext(wtDir, git, nil, core.NewSingleRepoScope(wtDir, "main"), nil, core.DefaultGateConfig())
	return mainDir, wtDir, baseSHA, endSHA, state, hctx
}

func TestFinishPlanEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("advanced main without conflict merges cleanly", func(t *testing.T) {
		mainDir, _, _, _, state, hctx := setupAcceptedFeature(t)
		_ = os.WriteFile(filepath.Join(mainDir, "other.go"), []byte("package app\n"), 0o644)
		_, _ = hctx.Git.Run(ctx, mainDir, "add", "other.go")
		_, _ = hctx.Git.Run(ctx, mainDir, "commit", "-m", "advance main")

		plan, err := finish.Plan(ctx, hctx, "demo", state)
		if err != nil {
			t.Fatalf("expected clean plan with advanced main, got %v", err)
		}
		if plan["main_commits"] == "" {
			t.Fatalf("expected main_commits populated")
		}
		fp, _ := finish.Fingerprint(plan)
		if _, err := finish.Merge(ctx, hctx, "demo", state, fp); err != nil {
			t.Fatalf("merge with advanced main failed: %v", err)
		}
	})

	t.Run("dirty checkout and stale fingerprint rejected", func(t *testing.T) {
		mainDir, _, _, _, state, hctx := setupAcceptedFeature(t)
		plan, err := finish.Plan(ctx, hctx, "demo", state)
		if err != nil {
			t.Fatal(err)
		}
		fp, _ := finish.Fingerprint(plan)

		// Dirty main blocks plan & merge.
		_ = os.WriteFile(filepath.Join(mainDir, "dirty.txt"), []byte("x"), 0o644)
		if _, err := finish.Plan(ctx, hctx, "demo", state); err == nil || !strings.Contains(err.Error(), "несохранённые изменения") {
			t.Fatalf("expected dirty main rejection, got %v", err)
		}
		_ = os.Remove(filepath.Join(mainDir, "dirty.txt"))

		// Advancing main invalidates old fingerprint!
		_ = os.WriteFile(filepath.Join(mainDir, "other.go"), []byte("package app\n"), 0o644)
		_, _ = hctx.Git.Run(ctx, mainDir, "add", "other.go")
		_, _ = hctx.Git.Run(ctx, mainDir, "commit", "-m", "advance")
		if _, err := finish.Merge(ctx, hctx, "demo", state, fp); err == nil || !strings.Contains(err.Error(), "План изменился") {
			t.Fatalf("expected stale fingerprint error, got %v", err)
		}
	})

	t.Run("main touching feature folder is rejected", func(t *testing.T) {
		mainDir, _, _, _, state, hctx := setupAcceptedFeature(t)
		p := filepath.Join(mainDir, "docs/features/demo/note.md")
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("conflict\n"), 0o644)
		_, _ = hctx.Git.Run(ctx, mainDir, "add", ".")
		_, _ = hctx.Git.Run(ctx, mainDir, "commit", "-m", "touch feature dir")

		if _, err := finish.Plan(ctx, hctx, "demo", state); err == nil || !strings.Contains(err.Error(), "изменила docs/features/demo") {
			t.Fatalf("expected main-touched-feature-folder error, got %v", err)
		}
	})

	t.Run("rewritten main history is rejected", func(t *testing.T) {
		mainDir, _, _, _, state, hctx := setupAcceptedFeature(t)
		_, _ = hctx.Git.Run(ctx, mainDir, "commit", "--amend", "-m", "rewritten init")
		if _, err := finish.Plan(ctx, hctx, "demo", state); err == nil || !strings.Contains(err.Error(), "история переписана") {
			t.Fatalf("expected rewritten main error, got %v", err)
		}
	})
}

func TestConfiguredFinish(t *testing.T) {
	for _, strategy := range []string{"squash", "ff-only", "no-ff", "manual"} {
		t.Run(strategy, func(t *testing.T) {
			main, wt, base, _, s, h := setupAcceptedFeature(t)
			ctx := context.Background()
			if _, err := h.Git.Run(ctx, main, "branch", "-m", "develop"); err != nil {
				t.Fatal(err)
			}
			h.Scope = core.NewSingleRepoScope(wt, "develop")
			s.Ticket = "APP-42"
			h.Config.Git = &core.GitConfig{DefaultBranch: "develop", MergeStrategy: strategy, MergeMessageTemplate: "chore: [{ticket}] merge {branch}", ArtifactsCommitMessage: "docs: [{ticket}] {slug}"}
			if strategy == "manual" {
				h.Config.Git.FinishMode = "manual"
			}
			plan, err := finish.Plan(ctx, h, "demo", s)
			if err != nil {
				t.Fatal(err)
			}
			fp, _ := finish.Fingerprint(plan)
			res, err := finish.Merge(ctx, h, "demo", s, fp)
			if err != nil {
				t.Fatal(err)
			}
			tip, _ := h.Git.Run(ctx, main, "rev-parse", "HEAD")
			if strategy == "manual" {
				if tip != base || res["commands"] == nil {
					t.Fatal(res)
				}
				return
			}
			subject, _ := h.Git.Run(ctx, main, "log", "-1", "--format=%s")
			want := "chore: [APP-42] merge feature/demo"
			if strategy == "ff-only" {
				want = "docs: [APP-42] demo"
			}
			if subject != want || tip != res["commit"] {
				t.Fatal(subject, res)
			}
			if strategy == "squash" {
				count, _ := h.Git.Run(ctx, main, "rev-list", "--count", base+"..HEAD")
				if count != "1" {
					t.Fatal(count)
				}
			}
		})
	}
}

// Keep all Git operations local while presenting a provider URL to the planner.
type localRemote struct {
	core.GitRunner
	host string
}

func (g localRemote) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if len(args) > 1 && args[0] == "remote" && args[1] == "get-url" {
		return "git@" + g.host + ":team/app.git", nil
	}
	return g.GitRunner.Run(ctx, dir, args...)
}

func TestPublish(t *testing.T) {
	for _, bin := range []string{"gh", "glab"} {
		t.Run(bin, func(t *testing.T) {
			ctx := context.Background()
			main, wt, base, end, s, h := setupAcceptedFeature(t)
			dir := t.TempDir()
			remote := filepath.Join(dir, "origin.git")
			for _, args := range [][]string{{"init", "--bare", remote}, {"remote", "add", "origin", remote}, {"push", "origin", "main"}} {
				if _, err := h.Git.Run(ctx, main, args...); err != nil {
					t.Fatal(err)
				}
			}
			host := "github.com"
			if bin == "glab" {
				host = "gitlab.com"
			}
			h.Git = localRemote{h.Git, host}
			log := filepath.Join(dir, "log")
			t.Setenv("LOG", log)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			script := `#!/bin/sh
echo "$@" >> "$LOG"
case "$2" in
list) if test -f "$LOG.created"; then echo '[{"url":"https://example.test/1"}]'; else echo '[]'; fi ;;
create) touch "$LOG.created";echo https://example.test/1 ;;
merge) if ! test -f "$LOG.retried"; then touch "$LOG.retried";exit 1;fi ;;
*) exit 2 ;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, bin), []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			h.Config.Git = &core.GitConfig{FinishMode: "pr", PR: &core.PRConfig{Squash: true, DeleteBranch: true, AutoMerge: true}}
			if _, err := finish.Plan(ctx, h, "demo", s); err == nil {
				t.Fatal("deny")
			}
			h.Config.Git.PushPolicy = "feature-only"
			plan, err := finish.Plan(ctx, h, "demo", s)
			if err != nil {
				t.Fatal(err)
			}
			fp, _ := finish.Fingerprint(plan)
			if _, err = finish.Merge(ctx, h, "demo", s, fp); err == nil {
				t.Fatal("expected transient merge error")
			}
			res, err := finish.Merge(ctx, h, "demo", s, fp)
			if err != nil {
				t.Fatal(err)
			}
			if res["pr_urls"].(map[string]string)["repo"] != "https://example.test/1" {
				t.Fatal(res)
			}
			data, _ := os.ReadFile(log)
			calls := string(data)
			flag := "--delete-branch"
			if bin == "glab" {
				flag = "--remove-source-branch"
			}
			if strings.Count(calls, " create ") != 1 || !strings.Contains(calls, "# Summary\nDone") || !strings.Contains(calls, flag) || !strings.Contains(calls, "--squash") || !strings.Contains(calls, end) {
				t.Fatal(calls)
			}
			head, _ := h.Git.Run(ctx, remote, "rev-parse", "refs/heads/feature/demo")
			target, _ := h.Git.Run(ctx, main, "rev-parse", "HEAD")
			local, _ := h.Git.Run(ctx, wt, "rev-parse", "HEAD")
			if head != end || local != end || target != base {
				t.Fatal(head, local, target)
			}
		})
	}
}
