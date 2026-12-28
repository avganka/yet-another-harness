package finish

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/ext"
	"github.com/alexkalmuk/ai-harness/internal/workspace"
)

type publication struct {
	Name                 string `json:"name"`
	Dir                  string `json:"worktree"`
	Remote               string `json:"remote"`
	Repository           string `json:"repository,omitempty"`
	SSHRemote            bool   `json:"ssh_remote,omitempty"`
	Branch               string `json:"branch"`
	Target               string `json:"target_branch"`
	Title                string `json:"title"`
	Hint                 string `json:"hint,omitempty"`
	ConnectorFingerprint string `json:"connector_fingerprint,omitempty"`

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
			if pr.Connector == "" {
				return fmt.Errorf("%s: режим pr требует git.pr.connector", name)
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
			item.Repository, item.SSHRemote, err = repository(raw)
			if err != nil {
				return err
			}
			_, publisher, fingerprint, err := item.openPublicationConnector(ctx)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			item.ConnectorFingerprint = fingerprint
			item.PR.Provider = publisher.Provider()
			item.Hint = publisher.Hint()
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

func repository(raw string) (string, bool, error) {
	if strings.HasPrefix(raw, "git@") {
		raw = "ssh://" + strings.Replace(raw, ":", "/", 1)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || strings.Count(u.Path, "/") < 2 {
		return "", false, fmt.Errorf("ожидался HTTPS или SSH URL репозитория")
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		return u.Host + strings.TrimSuffix(u.Path, ".git"), false, nil
	}
	return u.Hostname() + strings.TrimSuffix(u.Path, ".git"), true, nil
}

func (p publication) openPublicationConnector(ctx context.Context) (*ext.Service, *ext.Publisher, string, error) {
	if p.PR.Connector == "" {
		return nil, nil, "", fmt.Errorf("режим pr требует git.pr.connector")
	}
	home, err := ext.Home()
	if err != nil {
		return nil, nil, "", err
	}
	service, err := ext.Open(ctx, p.Dir, home)
	if err != nil {
		return nil, nil, "", err
	}
	publisher, fingerprint, err := service.PlanPublication(p.PR.Connector, ext.PublicationTarget{
		Repository: p.Repository, SSHRemote: p.SSHRemote, Head: p.Branch, Base: p.Target, Title: p.Title, Options: p.PR,
	})
	return service, publisher, fingerprint, err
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
	type connectorPublisher struct {
		service   *ext.Service
		publisher *ext.Publisher
	}
	connectors := make(map[string]connectorPublisher)
	for _, p := range items {
		service, publisher, fingerprint, openErr := p.openPublicationConnector(ctx)
		if openErr != nil {
			return nil, fmt.Errorf("%s: %w", p.Name, openErr)
		}
		if fingerprint != p.ConnectorFingerprint {
			return nil, fmt.Errorf("%s: конфигурация коннектора публикации изменилась", p.Name)
		}
		connectors[p.Name] = connectorPublisher{service: service, publisher: publisher}
		links[p.Name], err = publisher.Find(ctx, service)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.Name, err)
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
		connector := connectors[p.Name]
		if links[p.Name] == "" {
			links[p.Name], err = connector.publisher.EnsureOpen(ctx, connector.service, string(data))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", p.Name, err)
			}
		}
		if p.PR.AutoMerge {
			if err := connector.publisher.EnableAutoMerge(ctx, connector.service, sha); err != nil {
				return nil, fmt.Errorf("%s: %w", p.Name, err)
			}
		}
	}
	result["publish"] = items
	result["worktree"] = plan["worktree"]
	result["pr_urls"] = links
	return result, nil
}
