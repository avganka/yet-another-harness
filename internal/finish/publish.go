package finish

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

type publication struct {
	Name       string `json:"name"`
	Dir        string `json:"worktree"`
	Remote     string `json:"remote"`
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch"`
	Target     string `json:"target_branch"`
	Title      string `json:"title"`
	Hint       string `json:"hint,omitempty"`

	PR core.PRConfig `json:"pr"`
}

func planTarget(ctx context.Context, h *core.Context, dir, branch string, g core.GitConfig, publicationTarget bool) (string, error) {
	ref := "refs/heads/" + branch
	if publicationTarget && h.Config.EffectiveGit().FinishMode == "pr" {
		ref = "refs/remotes/" + g.Remote + "/" + branch
	}
	return h.Git.Run(ctx, dir, "rev-parse", "--verify", ref+"^{commit}")
}

func configurePlan(ctx context.Context, h *core.Context, slug string, s *core.FlowState, p map[string]any) error {
	g := h.Config.EffectiveGit()
	p["finish_mode"] = g.FinishMode
	p["sync_strategy"] = g.SyncStrategy
	p["commit_artifacts"] = g.ShouldCommitArtifacts(g.FinishMode) || (h.Scope.IsWorkspace() && g.CommitArtifacts == "local-only")
	title := slug
	if data, err := os.ReadFile(filepath.Join(h.Root, "docs", "features", slug, "summary.md")); err == nil {
		if first := strings.TrimSpace(strings.TrimPrefix(strings.SplitN(string(data), "\n", 2)[0], "#")); first != "" {
			title = first
		}
	}
	var pubs []publication
	configure := func(name string, r map[string]any, c core.GitConfig, send bool) error {
		branch := r["branch"].(string)
		target := r["default_branch"].(string)
		vars := map[string]string{"ticket": s.Ticket, "title": title, "slug": slug, "branch": branch, "default_branch": target}
		message := func(tmpl, def string) string {
			if tmpl == "" {
				tmpl = def
			}
			return core.RenderMessageTemplate(tmpl, vars)
		}
		if name == "repo" && r["files"] != nil {
			p["artifacts_message"] = message(c.ArtifactsCommitMessage, "Record {slug} feature artifacts")
		}
		r["merge_strategy"] = c.MergeStrategy
		r["merge_message"] = message(c.MergeMessageTemplate, "Merge {slug} into {default_branch}")
		if r["has_changes"] == false {
			return nil
		}
		if g.FinishMode == "local-merge" && c.MergeStrategy == "ff-only" {
			if ok, err := isAncestor(ctx, h.Git, r["worktree"].(string), r["main"].(string), r["source"].(string)); err != nil || !ok {
				return fmt.Errorf("%s: ff-only требует FLOW sync", name)
			}
		}
		if !send || g.FinishMode == "local-merge" {
			return nil
		}
		pr := c.EffectivePR()
		item := publication{
			Name: name, Dir: r["worktree"].(string), Remote: c.Remote,
			Branch: branch, Target: target, Title: message(pr.TitleTemplate, "[{ticket}] {title}"), PR: pr,
		}
		if g.FinishMode == "pr" {
			if c.PushPolicy == "deny" || c.Protected(branch) || branch == target {
				return fmt.Errorf("%s: push_policy запрещает push в %s", name, branch)
			}
			if r["files"] != nil && p["commit_artifacts"] == false {
				paths, err := h.Git.Run(ctx, item.Dir, "diff", "--name-only", r["main"].(string)+"..."+r["source"].(string), "--", "docs/features/"+slug)
				if err != nil {
					return err
				}
				if paths != "" {
					return fmt.Errorf("ветка уже содержит артефакты %s, проверь commit_artifacts перед публикацией", slug)
				}
			}
			if pr.AutoMerge && pr.Draft {
				return fmt.Errorf("draft несовместим с auto_merge")
			}
			raw, err := h.Git.Run(ctx, item.Dir, "remote", "get-url", "--push", "--all", c.Remote)
			if err != nil {
				return err
			}
			if strings.Contains(raw, "\n") {
				return fmt.Errorf("несколько push URL у %s", c.Remote)
			}
			item.Repository, err = repository(raw)
			if err != nil {
				return err
			}
			if pr.Provider == "auto" {
				host := strings.Split(item.Repository, "/")[0]
				switch {
				case host == "github.com":
					item.PR.Provider = "github"
				case strings.Contains(host, "gitlab"):
					item.PR.Provider = "gitlab"
				default:
					return fmt.Errorf("укажи git.pr.provider для %s", host)
				}
			}
		}
		if item.PR.Provider == "github" && !pr.AutoMerge && (pr.Squash || pr.DeleteBranch) {
			item.Hint = "GitHub: при ручном слиянии выбери запрошенные параметры squash и удаления ветки."
		}
		pubs = append(pubs, item)
		return nil
	}
	_, rootAffected := s.Repos[workspace.WorkspaceRepoName]
	if err := configure("repo", p, g, !h.Scope.IsWorkspace() || rootAffected); err != nil {
		return err
	}
	repos, _ := p["repos"].(map[string]any)
	for name, v := range repos {
		r := v.(map[string]any)
		cfg, err := core.LoadGateConfig(r["main_path"].(string))
		if err != nil {
			return err
		}
		c := core.MergeGitConfig(h.Config.Git, cfg.Git)
		if c.FinishMode != g.FinishMode {
			return fmt.Errorf("%s: finish_mode должен совпадать с workspace", name)
		}
		if err = configure(name, r, c, true); err != nil {
			return err
		}
	}
	sort.Slice(pubs, func(i, j int) bool { return pubs[i].Name < pubs[j].Name })
	if g.FinishMode == "pr" && len(pubs) == 0 {
		return fmt.Errorf("нет изменений для PR/MR")
	}
	p["publish"] = pubs
	return nil
}

func repository(raw string) (string, error) {
	if strings.HasPrefix(raw, "git@") {
		raw = "ssh://" + strings.Replace(raw, ":", "/", 1)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || strings.Count(u.Path, "/") < 2 {
		return "", fmt.Errorf("ожидался HTTPS или SSH URL репозитория")
	}
	return u.Hostname() + strings.TrimSuffix(u.Path, ".git"), nil
}

func (p publication) cli(ctx context.Context, args ...string) (string, error) {
	bin := "gh"
	repo := p.Repository
	if p.PR.Provider == "gitlab" {
		bin = "glab"
		repo = "https://" + repo
	}
	cmd := exec.CommandContext(ctx, bin, append(args, "--repo", repo)...)
	cmd.Dir = p.Dir
	if bin == "gh" && args[1] == "merge" {
		// gh --delete-branch must not operate on a local checkout.
		cmd.Dir = os.TempDir()
	}
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if e, ok := err.(*exec.ExitError); ok {
		return "", fmt.Errorf("%s: %w %s", bin, err, e.Stderr)
	}
	return strings.TrimSpace(string(out)), err
}

func (p publication) existing(ctx context.Context) (string, error) {
	args := []string{"pr", "list", "--state", "open", "--head", p.Branch, "--base", p.Target, "--json", "url,isCrossRepository"}
	if p.PR.Provider == "gitlab" {
		args = []string{"mr", "list", "--source-branch", p.Branch, "--target-branch", p.Target, "--output", "json"}
	}
	out, err := p.cli(ctx, args...)
	if err != nil {
		return "", err
	}
	var list []struct {
		URL               string
		Web               string `json:"web_url"`
		IsCrossRepository bool
		Source            int `json:"source_project_id"`
		Target            int `json:"target_project_id"`
	}
	if err = json.Unmarshal([]byte(out), &list); err != nil {
		return "", err
	}
	for _, r := range list {
		if r.IsCrossRepository || r.Source != r.Target {
			continue
		}
		if r.Web != "" {
			return r.Web, nil
		}
		if r.URL != "" {
			return r.URL, nil
		}
	}
	return "", nil
}
func (p publication) open(ctx context.Context, body, sha, link string) (string, error) {
	lab := p.PR.Provider == "gitlab"
	if link == "" {
		args := []string{"pr", "create", "--head", p.Branch, "--base", p.Target, "--title", p.Title, "--body", body}
		if lab {
			args = []string{"mr", "create", "--source-branch", p.Branch, "--target-branch", p.Target, "--title", p.Title, "--description", body, "--yes"}
			if p.PR.Squash {
				args = append(args, "--squash-before-merge")
			}
			if p.PR.DeleteBranch {
				args = append(args, "--remove-source-branch")
			}
		}
		if p.PR.Draft {
			args = append(args, "--draft")
		}
		if len(p.PR.Labels) > 0 {
			args = append(args, "--label", strings.Join(p.PR.Labels, ","))
		}
		if len(p.PR.Reviewers) > 0 {
			args = append(args, "--reviewer", strings.Join(p.PR.Reviewers, ","))
		}
		out, err := p.cli(ctx, args...)
		if err != nil {
			return "", err
		}
		for _, word := range strings.Fields(out) {
			if strings.HasPrefix(word, "https://") || strings.HasPrefix(word, "http://") {
				link = word
			}
		}
		if link == "" {
			link, err = p.existing(ctx)
			if err != nil || link == "" {
				return "", fmt.Errorf("%s: проверь создание PR/MR: %s", p.Name, out)
			}
		}
	}
	if p.PR.AutoMerge {
		args := []string{"pr", "merge", link, "--auto", "--match-head-commit", sha}
		if lab {
			args = []string{"mr", "merge", link, "--auto-merge", "--yes", "--sha", sha}
		}
		if p.PR.Squash {
			args = append(args, "--squash")
		} else if !lab {
			args = append(args, "--merge")
		}
		if p.PR.DeleteBranch {
			if lab {
				args = append(args, "--remove-source-branch")
			} else {
				args = append(args, "--delete-branch")
			}
		}
		if _, err := p.cli(ctx, args...); err != nil {
			return link, fmt.Errorf("%s: %w", link, err)
		}
	}
	return link, nil
}

func publish(ctx context.Context, h *core.Context, slug string, plan map[string]any) (map[string]any, error) {
	items := plan["publish"].([]publication)
	result := map[string]any{"finish_mode": plan["finish_mode"], "branch": plan["branch"], "source": plan["source"]}
	if plan["finish_mode"] == "manual" {
		var commands []string
		for _, p := range items {
			commands = append(commands, fmt.Sprintf("git -C %s push -u %s %s", core.ShellQuote(p.Dir), core.ShellQuote(p.Remote), core.ShellQuote(p.Branch)))
		}
		result["commands"] = commands
		return result, nil
	}
	rel := "docs/features/" + slug + "/summary.md"
	data, err := os.ReadFile(filepath.Join(h.Root, rel))
	if err != nil {
		return nil, err
	}
	if core.BytesDigest(data) != plan["files"].(map[string]string)[rel] {
		return nil, fmt.Errorf("summary.md изменён")
	}
	links := map[string]string{}
	for _, p := range items {
		links[p.Name], err = p.existing(ctx)
		if err != nil {
			return nil, err
		}
	}
	for _, p := range items {
		r := plan
		if p.Dir != plan["worktree"] {
			r = plan["repos"].(map[string]any)[p.Name].(map[string]any)
		}
		sha := r["source"].(string)
		if _, err = h.Git.Run(ctx, p.Dir, "push", "--no-follow-tags", "--", p.Remote, sha+":refs/heads/"+p.Branch); err != nil {
			return nil, err
		}
		links[p.Name], err = p.open(ctx, string(data), sha, links[p.Name])
		if err != nil {
			return nil, err
		}
	}
	result["publish"] = items
	result["worktree"] = plan["worktree"]
	result["pr_urls"] = links
	return result, nil
}
