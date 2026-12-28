package ext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

const (
	findChangeRequest   = "find_change_request"
	createChangeRequest = "create_change_request"
)

var repositorySegment = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// PublicationTarget describes a same-repository request for an already published branch.
type PublicationTarget struct {
	Repository string // Web host followed by the remote repository path
	SSHRemote  bool   // True when Repository came from an SSH Git remote (no HTTP port)
	Head       string
	Base       string
	Title      string
	Options    core.PRConfig
}

// Publisher uses the configured connector's origin, authentication and policy.
type Publisher struct {
	connector Connector
	target    PublicationTarget
	repo      forgeRepository
	endpoint  url.URL
	web       url.URL
	project   string
}

// PlanPublication resolves and validates a connector without issuing requests.
func (s *Service) PlanPublication(name string, target PublicationTarget) (*Publisher, string, error) {
	c, ok := s.Connectors[name]
	if !ok {
		return nil, "", fmt.Errorf("unknown publication connector %q", name)
	}
	if !c.allows(findChangeRequest) || !c.allows(createChangeRequest) {
		return nil, "", errors.New("FORBIDDEN: publication requires find_change_request and create_change_request")
	}
	p, err := newPublisher(c, target, true)
	if err != nil {
		return nil, "", err
	}
	fingerprint, err := c.fingerprint(s.Root)
	if err != nil {
		return nil, "", err
	}
	return p, fingerprint, nil
}

func newPublisher(c Connector, target PublicationTarget, gitRemote bool) (*Publisher, error) {
	if c.Publication == "" {
		return nil, fmt.Errorf("connector %q does not enable publication", c.Name)
	}
	if provider := target.Options.Provider; provider != "" && provider != "auto" && provider != c.Publication {
		return nil, errors.New("publication connector and git.pr.provider disagree")
	}
	if strings.TrimSpace(target.Head) == "" || strings.TrimSpace(target.Base) == "" || target.Head == target.Base ||
		strings.ContainsAny(target.Head+target.Base, ":\r\n\x00") {
		return nil, errors.New("publication requires distinct head and base branch names")
	}
	if target.Options.AutoMerge && target.Options.Draft {
		return nil, errors.New("publication does not allow draft with auto_merge")
	}
	repo, err := resolveForgeRepository(c, target.Repository, gitRemote, target.SSHRemote)
	if err != nil {
		return nil, err
	}
	suffix := "/merge_requests"
	if c.Publication == "github" {
		suffix = "/pulls"
	}
	endpoint, err := repo.endpoint(suffix)
	if err != nil {
		return nil, err
	}
	return &Publisher{connector: c, target: target, repo: repo, endpoint: endpoint, web: repo.web, project: repo.project}, nil
}

type forgeRepository struct {
	api     url.URL
	web     url.URL
	project string
	path    string
}

func (r forgeRepository) endpoint(suffix string) (url.URL, error) {
	endpoint := r.api
	err := appendHTTPPath(&endpoint, r.path+suffix)
	return endpoint, err
}

func resolveForgeRepository(c Connector, repository string, gitRemote, sshRemote bool) (forgeRepository, error) {
	base, _ := url.Parse(c.BaseURL)
	web := *base
	web.RawPath = ""
	pathPrefix := strings.TrimRight(base.Path, "/")
	switch c.Publication {
	case "github":
		if strings.EqualFold(base.Host, "api.github.com") {
			if pathPrefix != "" {
				return forgeRepository{}, errors.New("GitHub.com publication requires the API root")
			}
			web.Host = "github.com"
			web.Path = ""
		} else {
			var ok bool
			web.Path, ok = strings.CutSuffix(pathPrefix, "/api/v3")
			if !ok {
				return forgeRepository{}, errors.New("GitHub Enterprise publication requires a base_url ending in /api/v3")
			}
		}
	case "gitlab":
		var ok bool
		web.Path, ok = strings.CutSuffix(pathPrefix, "/api/v4")
		if !ok {
			return forgeRepository{}, errors.New("GitLab publication requires a base_url ending in /api/v4")
		}
	}
	webPrefix := strings.TrimRight(web.Path, "/") + "/"
	project := repository
	if gitRemote {
		host, remotePath, _ := strings.Cut(repository, "/")
		if !remoteHostMatches(&web, host, sshRemote) {
			return forgeRepository{}, errors.New("FORBIDDEN: publication connector does not match the Git remote host")
		}
		var ok bool
		project, ok = strings.CutPrefix("/"+remotePath, webPrefix)
		if !ok {
			return forgeRepository{}, errors.New("Git remote is outside the connector's web URL prefix")
		}
	}
	segments := strings.Split(project, "/")
	for _, segment := range segments {
		if !repositorySegment.MatchString(segment) || segment == "." || segment == ".." {
			return forgeRepository{}, errors.New("invalid publication repository path")
		}
	}
	if len(segments) < 2 || (c.Publication == "github" && len(segments) != 2) {
		return forgeRepository{}, errors.New("invalid publication repository path")
	}
	web.Path = webPrefix + project
	path := "/projects/" + url.PathEscape(project)
	if c.Publication == "github" {
		path = "/repos/" + url.PathEscape(segments[0]) + "/" + url.PathEscape(segments[1])
	}
	return forgeRepository{api: *base, web: web, project: project, path: path}, nil
}

func remoteHostMatches(web *url.URL, remoteHost string, sshRemote bool) bool {
	if sshRemote {
		return strings.EqualFold(web.Hostname(), remoteHost)
	}
	parsed, err := url.Parse(web.Scheme + "://" + remoteHost)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	if !strings.EqualFold(web.Hostname(), parsed.Hostname()) {
		return false
	}
	return effectivePort(web) == effectivePort(parsed)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	if strings.EqualFold(u.Scheme, "http") {
		return "80"
	}
	return ""
}

func (p *Publisher) Provider() string { return p.connector.Publication }

func (p *Publisher) Hint() string {
	opts := p.target.Options
	if p.connector.Publication == "github" {
		if !opts.AutoMerge && (opts.Squash || opts.DeleteBranch) {
			return "GitHub: при ручном слиянии выбери запрошенные параметры squash и удаления ветки."
		}
		if opts.AutoMerge && opts.DeleteBranch {
			return "GitHub: удаление ветки при auto_merge настраивается на уровне репозитория."
		}
	}
	return ""
}

func (p *Publisher) request(ctx context.Context, s *Service, action, method string, endpoint *url.URL, body []byte) ([]byte, error) {
	c, _, secrets, _, err := s.prepare(p.connector.Name, action)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	data, err := doHTTP(ctx, c, secrets, method, endpoint, body)
	if err != nil {
		return nil, errors.New(redact(err.Error(), redactions(c, secrets)))
	}
	return data, nil
}

type publicationRef struct {
	Ref  string `json:"ref"`
	Repo *struct {
		Name string `json:"full_name"`
	} `json:"repo"`
}

type publicationResult struct {
	HTML          string         `json:"html_url"`
	Web           string         `json:"web_url"`
	State         string         `json:"state"`
	Number        int            `json:"number"`
	IID           int            `json:"iid"`
	NodeID        string         `json:"node_id"`
	Head          publicationRef `json:"head"`
	Base          publicationRef `json:"base"`
	Source        string         `json:"source_branch"`
	Target        string         `json:"target_branch"`
	SourceProject int            `json:"source_project_id"`
	TargetProject int            `json:"target_project_id"`
}

func (p *Publisher) resultID(result publicationResult) (int, error) {
	if p.connector.Publication == "gitlab" && result.IID > 0 {
		return result.IID, nil
	}
	if p.connector.Publication == "github" && result.Number > 0 {
		return result.Number, nil
	}
	uri, err := p.resultURL(result)
	if err != nil {
		return 0, err
	}
	idx := strings.LastIndex(uri, "/")
	if idx < 0 {
		return 0, errors.New("publication API did not return a PR/MR number")
	}
	return strconv.Atoi(uri[idx+1:])
}

func (p *Publisher) resultURL(result publicationResult) (string, error) {
	raw, suffix := result.HTML, "/pull/"
	if p.connector.Publication == "gitlab" {
		raw, suffix = result.Web, "/-/merge_requests/"
	}
	u, err := url.Parse(raw)
	if err != nil || !sameOrigin(&p.web, u) || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("publication API returned an invalid PR/MR URL")
	}
	path, prefix := u.Path, p.web.Path+suffix
	if p.connector.Publication == "github" {
		path, prefix = strings.ToLower(path), strings.ToLower(prefix)
	}
	number, ok := strings.CutPrefix(path, prefix)
	id, idErr := strconv.Atoi(number)
	if !ok || idErr != nil || id <= 0 || strconv.Itoa(id) != number {
		return "", errors.New("publication API returned a URL outside the expected repository")
	}
	return u.String(), nil
}

func (p *Publisher) matches(item publicationResult) bool {
	if p.connector.Publication == "gitlab" {
		return item.State == "opened" && item.Source == p.target.Head && item.Target == p.target.Base &&
			item.SourceProject > 0 && item.SourceProject == item.TargetProject
	}
	return item.State == "open" && item.Head.Ref == p.target.Head && item.Base.Ref == p.target.Base &&
		item.Head.Repo != nil && item.Base.Repo != nil &&
		strings.EqualFold(item.Head.Repo.Name, p.project) && strings.EqualFold(item.Base.Repo.Name, p.project)
}

func (p *Publisher) Find(ctx context.Context, s *Service) (string, error) {
	item, uri, err := p.findResult(ctx, s)
	if err != nil || item == nil {
		return "", err
	}
	return uri, nil
}

func (p *Publisher) findResult(ctx context.Context, s *Service) (*publicationResult, string, error) {
	ctx, cancel := context.WithTimeout(ctx, p.connector.timeout())
	defer cancel()
	query := url.Values{"per_page": {"100"}}
	if p.connector.Publication == "github" {
		owner, _, _ := strings.Cut(p.project, "/")
		query.Set("state", "open")
		query.Set("head", owner+":"+p.target.Head)
		query.Set("base", p.target.Base)
	} else {
		query.Set("state", "opened")
		query.Set("scope", "all")
		query.Set("source_branch", p.target.Head)
		query.Set("target_branch", p.target.Base)
	}
	for page := 1; page <= 20; page++ {
		endpoint := p.endpoint
		query.Set("page", strconv.Itoa(page))
		endpoint.RawQuery = query.Encode()
		data, err := p.request(ctx, s, findChangeRequest, http.MethodGet, &endpoint, nil)
		if err != nil {
			return nil, "", err
		}
		var list []publicationResult
		if err := json.Unmarshal(data, &list); err != nil || list == nil {
			return nil, "", errors.New("publication API returned an invalid PR/MR list")
		}
		for _, item := range list {
			if p.matches(item) {
				uri, err := p.resultURL(item)
				if err != nil {
					return nil, "", err
				}
				matched := item
				return &matched, uri, nil
			}
		}
		if len(list) < 100 {
			return nil, "", nil
		}
	}
	return nil, "", errors.New("publication lookup exceeded the page limit")
}

// EnsureOpen reuses an existing request before attempting a write.
func (p *Publisher) EnsureOpen(ctx context.Context, s *Service, description string) (string, error) {
	if strings.TrimSpace(p.target.Title) == "" {
		return "", errors.New("publication requires a title")
	}
	if _, existing, err := p.findResult(ctx, s); err != nil || existing != "" {
		return existing, err
	}
	_, uri, err := p.create(ctx, s, description)
	return uri, err
}

// EnableAutoMerge enables provider auto-merge pinned to the pushed commit SHA.
func (p *Publisher) EnableAutoMerge(ctx context.Context, s *Service, sha string) error {
	if !p.target.Options.AutoMerge {
		return nil
	}
	item, _, err := p.findResult(ctx, s)
	if err != nil {
		return err
	}
	if item == nil {
		return errors.New("cannot enable auto_merge: open PR/MR not found")
	}
	if p.connector.Publication == "gitlab" {
		id, err := p.resultID(*item)
		if err != nil {
			return err
		}
		endpoint, err := p.repo.endpoint(fmt.Sprintf("/merge_requests/%d/merge", id))
		if err != nil {
			return err
		}
		payload := map[string]any{
			"merge_when_pipeline_succeeds": true,
			"sha":                          sha,
		}
		if p.target.Options.Squash {
			payload["squash"] = true
		}
		if p.target.Options.DeleteBranch {
			payload["should_remove_source_branch"] = true
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = p.request(ctx, s, createChangeRequest, http.MethodPut, &endpoint, encoded)
		return err
	}
	if item.NodeID == "" {
		return errors.New("GitHub auto_merge requires pull request node_id")
	}
	gql := p.repo.api
	gql.RawPath = ""
	if strings.EqualFold(gql.Host, "api.github.com") {
		gql.Path = "/graphql"
	} else {
		gql.Path = strings.TrimSuffix(strings.TrimRight(gql.Path, "/"), "/v3") + "/graphql"
	}
	method := "MERGE"
	if p.target.Options.Squash {
		method = "SQUASH"
	}
	payload := map[string]any{
		"query": `mutation($pullRequestId: ID!, $mergeMethod: PullRequestMergeMethod!, $expectedHeadOid: GitObjectID!) { enablePullRequestAutoMerge(input: {pullRequestId: $pullRequestId, mergeMethod: $mergeMethod, expectedHeadOid: $expectedHeadOid}) { pullRequest { url } } }`,
		"variables": map[string]any{
			"pullRequestId":   item.NodeID,
			"mergeMethod":     method,
			"expectedHeadOid": sha,
		},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	data, err := p.request(ctx, s, createChangeRequest, http.MethodPost, &gql, encoded)
	if err != nil {
		return err
	}
	var resp struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return errors.New("GitHub GraphQL returned invalid auto_merge response")
	}
	if len(resp.Errors) > 0 {
		return fmt.Errorf("GitHub auto_merge failed: %s", resp.Errors[0].Message)
	}
	return nil
}

func (p *Publisher) resolveGitLabReviewers(ctx context.Context, s *Service, usernames []string) ([]int, error) {
	ids := make([]int, 0, len(usernames))
	for _, username := range usernames {
		endpoint := p.repo.api
		if err := appendHTTPPath(&endpoint, "/users"); err != nil {
			return nil, err
		}
		endpoint.RawQuery = url.Values{"username": {username}}.Encode()
		data, err := p.request(ctx, s, findChangeRequest, http.MethodGet, &endpoint, nil)
		if err != nil {
			return nil, err
		}
		var users []struct {
			ID       int    `json:"id"`
			Username string `json:"username"`
		}
		if err := json.Unmarshal(data, &users); err != nil {
			return nil, errors.New("GitLab users API returned an invalid response")
		}
		var found int
		for _, u := range users {
			if strings.EqualFold(u.Username, username) && u.ID > 0 {
				found = u.ID
				break
			}
		}
		if found == 0 {
			return nil, fmt.Errorf("GitLab reviewer %q not found", username)
		}
		ids = append(ids, found)
	}
	return ids, nil
}

func (p *Publisher) applyGitHubMetadata(ctx context.Context, s *Service, result publicationResult) error {
	options := p.target.Options
	if len(options.Labels) == 0 && len(options.Reviewers) == 0 {
		return nil
	}
	number, err := p.resultID(result)
	if err != nil {
		return err
	}
	if len(options.Labels) > 0 {
		endpoint, err := p.repo.endpoint(fmt.Sprintf("/issues/%d/labels", number))
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(map[string]any{"labels": options.Labels})
		if err != nil {
			return err
		}
		if _, err := p.request(ctx, s, createChangeRequest, http.MethodPost, &endpoint, encoded); err != nil {
			return err
		}
	}
	if len(options.Reviewers) > 0 {
		endpoint, err := p.repo.endpoint(fmt.Sprintf("/pulls/%d/requested_reviewers", number))
		if err != nil {
			return err
		}
		var users, teams []string
		for _, r := range options.Reviewers {
			if _, team, ok := strings.Cut(r, "/"); ok && team != "" {
				teams = append(teams, team)
			} else {
				users = append(users, r)
			}
		}
		payload := map[string]any{}
		if len(users) > 0 {
			payload["reviewers"] = users
		}
		if len(teams) > 0 {
			payload["team_reviewers"] = teams
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if _, err := p.request(ctx, s, createChangeRequest, http.MethodPost, &endpoint, encoded); err != nil {
			return err
		}
	}
	return nil
}

func (p *Publisher) create(ctx context.Context, s *Service, description string) (*publicationResult, string, error) {
	body := map[string]any{"title": p.target.Title}
	options := p.target.Options
	if p.connector.Publication == "github" {
		body["head"], body["base"], body["body"], body["draft"] = p.target.Head, p.target.Base, description, options.Draft
	} else {
		body["source_branch"], body["target_branch"], body["description"] = p.target.Head, p.target.Base, description
		if options.Draft && !strings.HasPrefix(strings.ToLower(p.target.Title), "draft:") {
			body["title"] = "Draft: " + p.target.Title
		}
		if options.Squash {
			body["squash"] = true
		}
		if options.DeleteBranch {
			body["remove_source_branch"] = true
		}
		if len(options.Labels) > 0 {
			body["labels"] = strings.Join(options.Labels, ",")
		}
		if len(options.Reviewers) > 0 {
			ids, err := p.resolveGitLabReviewers(ctx, s, options.Reviewers)
			if err != nil {
				return nil, "", err
			}
			body["reviewer_ids"] = ids
		}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, "", err
	}
	data, createErr := p.request(ctx, s, createChangeRequest, http.MethodPost, &p.endpoint, encoded)
	if createErr == nil {
		var result publicationResult
		if json.Unmarshal(data, &result) == nil {
			if !p.matches(result) {
				createErr = errors.New("publication API returned a mismatched PR/MR")
			} else if uri, err := p.resultURL(result); err == nil {
				if p.connector.Publication == "github" {
					if err := p.applyGitHubMetadata(ctx, s, result); err != nil {
						return &result, uri, err
					}
				}
				return &result, uri, nil
			} else {
				createErr = err
			}
		} else {
			createErr = errors.New("publication API returned an invalid PR/MR")
		}
	}
	// A lost response or a concurrent publisher may leave the request open.
	// Reconcile by reading only. A second POST can create unwanted side effects.
	if existing, uri, err := p.findResult(ctx, s); err == nil && existing != nil {
		if p.connector.Publication == "github" {
			if err := p.applyGitHubMetadata(ctx, s, *existing); err != nil {
				return existing, uri, err
			}
		}
		return existing, uri, nil
	}
	return nil, "", createErr
}
