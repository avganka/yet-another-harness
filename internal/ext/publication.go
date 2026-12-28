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

type forgeProvider interface {
	name() string
	resolveWebURL(base *url.URL) (url.URL, error)
	validateSegments(segments []string) error
	repoAPIPath(project string, segments []string) string
	changeRequestSuffix() string
	hint(opts core.PRConfig) string
	resultID(result publicationResult) int
	resultURLParts(result publicationResult) (raw, suffix string, caseInsensitive bool)
	matches(item publicationResult, project, head, base string) bool
	listQuery(project, head, base string) url.Values
	createBody(ctx context.Context, p *Publisher, description string) (map[string]any, error)
	postCreate(ctx context.Context, p *Publisher, result publicationResult) error
	enableAutoMerge(ctx context.Context, p *Publisher, item publicationResult, sha string) error
	tagPaths(name string) (createPath, getPath string)
	tagCreateBody(name, sha string) map[string]string
	checkTag(result tagResult, input tagInput) error
	commitPath(sha string) string
	resolvedCommitSHA(shaField, idField string) string
}

func providerFor(kind string) (forgeProvider, error) {
	switch kind {
	case "github":
		return githubProvider{}, nil
	case "gitlab":
		return gitlabProvider{}, nil
	default:
		return nil, fmt.Errorf("unsupported publication provider %q", kind)
	}
}

type githubProvider struct{}

func (githubProvider) name() string { return "github" }

func (githubProvider) resolveWebURL(base *url.URL) (url.URL, error) {
	web := *base
	web.RawPath = ""
	pathPrefix := strings.TrimRight(base.Path, "/")
	if strings.EqualFold(base.Host, "api.github.com") {
		if pathPrefix != "" {
			return url.URL{}, errors.New("GitHub.com publication requires the API root")
		}
		web.Host = "github.com"
		web.Path = ""
		return web, nil
	}
	var ok bool
	web.Path, ok = strings.CutSuffix(pathPrefix, "/api/v3")
	if !ok {
		return url.URL{}, errors.New("GitHub Enterprise publication requires a base_url ending in /api/v3")
	}
	return web, nil
}

func (githubProvider) validateSegments(segments []string) error {
	if len(segments) != 2 {
		return errors.New("invalid publication repository path")
	}
	return nil
}

func (githubProvider) repoAPIPath(_ string, segments []string) string {
	return "/repos/" + url.PathEscape(segments[0]) + "/" + url.PathEscape(segments[1])
}

func (githubProvider) changeRequestSuffix() string { return "/pulls" }

func (githubProvider) hint(opts core.PRConfig) string {
	if !opts.AutoMerge && (opts.Squash || opts.DeleteBranch) {
		return "GitHub: при ручном слиянии выбери запрошенные параметры squash и удаления ветки."
	}
	if opts.AutoMerge && opts.DeleteBranch {
		return "GitHub: удаление ветки при auto_merge настраивается на уровне репозитория."
	}
	return ""
}

func (githubProvider) resultID(result publicationResult) int { return result.Number }

func (githubProvider) resultURLParts(result publicationResult) (string, string, bool) {
	return result.HTML, "/pull/", true
}

func (githubProvider) matches(item publicationResult, project, head, base string) bool {
	return item.State == "open" && item.Head.Ref == head && item.Base.Ref == base &&
		item.Head.Repo != nil && item.Base.Repo != nil &&
		strings.EqualFold(item.Head.Repo.Name, project) && strings.EqualFold(item.Base.Repo.Name, project)
}

func (githubProvider) listQuery(project, head, base string) url.Values {
	owner, _, _ := strings.Cut(project, "/")
	return url.Values{
		"per_page": {"100"},
		"state":    {"open"},
		"head":     {owner + ":" + head},
		"base":     {base},
	}
}

func (githubProvider) createBody(_ context.Context, p *Publisher, description string) (map[string]any, error) {
	return map[string]any{
		"title": p.target.Title,
		"head":  p.target.Head,
		"base":  p.target.Base,
		"body":  description,
		"draft": p.target.Options.Draft,
	}, nil
}

func (githubProvider) postCreate(ctx context.Context, p *Publisher, result publicationResult) error {
	return p.applyGitHubMetadata(ctx, result)
}

func (githubProvider) enableAutoMerge(ctx context.Context, p *Publisher, item publicationResult, sha string) error {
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
	data, secrets, err := p.requestWithSecrets(ctx, createChangeRequest, http.MethodPost, &gql, encoded)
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
		msg := Compact(redact(resp.Errors[0].Message, redactions(p.connector, secrets)), 200)
		return fmt.Errorf("GitHub auto_merge failed: %s", msg)
	}
	return nil
}

func (githubProvider) tagPaths(name string) (string, string) {
	return "/git/refs", "/git/ref/tags/" + url.PathEscape(name)
}

func (githubProvider) tagCreateBody(name, sha string) map[string]string {
	return map[string]string{"ref": "refs/tags/" + name, "sha": sha}
}

func (githubProvider) checkTag(result tagResult, input tagInput) error {
	if result.Ref != "refs/tags/"+input.Name || !fullCommitSHA.MatchString(result.Object.SHA) {
		return errors.New("tag API returned an unexpected reference")
	}
	if result.Object.Type != "commit" || !strings.EqualFold(result.Object.SHA, input.SHA) {
		return errTagConflict
	}
	return nil
}

func (githubProvider) commitPath(sha string) string                { return "/git/commits/" + sha }
func (githubProvider) resolvedCommitSHA(shaField, _ string) string { return shaField }

type gitlabProvider struct{}

func (gitlabProvider) name() string { return "gitlab" }

func (gitlabProvider) resolveWebURL(base *url.URL) (url.URL, error) {
	web := *base
	web.RawPath = ""
	pathPrefix := strings.TrimRight(base.Path, "/")
	var ok bool
	web.Path, ok = strings.CutSuffix(pathPrefix, "/api/v4")
	if !ok {
		return url.URL{}, errors.New("GitLab publication requires a base_url ending in /api/v4")
	}
	return web, nil
}

func (gitlabProvider) validateSegments(segments []string) error {
	if len(segments) < 2 {
		return errors.New("invalid publication repository path")
	}
	return nil
}

func (gitlabProvider) repoAPIPath(project string, _ []string) string {
	return "/projects/" + url.PathEscape(project)
}

func (gitlabProvider) changeRequestSuffix() string { return "/merge_requests" }
func (gitlabProvider) hint(core.PRConfig) string   { return "" }

func (gitlabProvider) resultID(result publicationResult) int { return result.IID }

func (gitlabProvider) resultURLParts(result publicationResult) (string, string, bool) {
	return result.Web, "/-/merge_requests/", false
}

func (gitlabProvider) matches(item publicationResult, _, head, base string) bool {
	return item.State == "opened" && item.Source == head && item.Target == base &&
		item.SourceProject > 0 && item.SourceProject == item.TargetProject
}

func (gitlabProvider) listQuery(_, head, base string) url.Values {
	return url.Values{
		"per_page":      {"100"},
		"state":         {"opened"},
		"scope":         {"all"},
		"source_branch": {head},
		"target_branch": {base},
	}
}

func (gitlabProvider) createBody(ctx context.Context, p *Publisher, description string) (map[string]any, error) {
	options := p.target.Options
	body := map[string]any{
		"title":         p.target.Title,
		"source_branch": p.target.Head,
		"target_branch": p.target.Base,
		"description":   description,
	}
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
		ids, err := p.resolveGitLabReviewers(ctx, options.Reviewers)
		if err != nil {
			return nil, err
		}
		body["reviewer_ids"] = ids
	}
	return body, nil
}

func (gitlabProvider) postCreate(context.Context, *Publisher, publicationResult) error { return nil }

func (gitlabProvider) enableAutoMerge(ctx context.Context, p *Publisher, item publicationResult, sha string) error {
	id, err := p.resultID(item)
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
	_, err = p.request(ctx, createChangeRequest, http.MethodPut, &endpoint, encoded)
	return err
}

func (gitlabProvider) tagPaths(name string) (string, string) {
	return "/repository/tags", "/repository/tags/" + url.PathEscape(name)
}

func (gitlabProvider) tagCreateBody(name, sha string) map[string]string {
	return map[string]string{"tag_name": name, "ref": sha}
}

func (gitlabProvider) checkTag(result tagResult, input tagInput) error {
	if result.Name != input.Name || !fullCommitSHA.MatchString(result.Commit.ID) {
		return errors.New("tag API returned an unexpected reference")
	}
	if !strings.EqualFold(result.Commit.ID, input.SHA) {
		return errTagConflict
	}
	return nil
}

func (gitlabProvider) commitPath(sha string) string               { return "/repository/commits/" + sha }
func (gitlabProvider) resolvedCommitSHA(_, idField string) string { return idField }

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
	service   *Service
	connector Connector
	provider  forgeProvider
	target    PublicationTarget
	repo      forgeRepository
	endpoint  url.URL
	web       url.URL
	project   string
	last      *publicationResult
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
	p, err := newPublisher(s, c, target, true)
	if err != nil {
		return nil, "", err
	}
	fingerprint, err := c.fingerprint(s.Root)
	if err != nil {
		return nil, "", err
	}
	return p, fingerprint, nil
}

func newPublisher(s *Service, c Connector, target PublicationTarget, gitRemote bool) (*Publisher, error) {
	if c.Publication == "" {
		return nil, fmt.Errorf("connector %q does not enable publication", c.Name)
	}
	provider, err := providerFor(c.Publication)
	if err != nil {
		return nil, err
	}
	if requested := target.Options.Provider; requested != "" && requested != "auto" && requested != provider.name() {
		return nil, errors.New("publication connector and git.pr.provider disagree")
	}
	if strings.TrimSpace(target.Head) == "" || strings.TrimSpace(target.Base) == "" || target.Head == target.Base ||
		strings.ContainsAny(target.Head+target.Base, ":\r\n\x00") {
		return nil, errors.New("publication requires distinct head and base branch names")
	}
	if target.Options.AutoMerge && target.Options.Draft {
		return nil, errors.New("publication does not allow draft with auto_merge")
	}
	repo, err := resolveForgeRepository(c, provider, target.Repository, gitRemote, target.SSHRemote)
	if err != nil {
		return nil, err
	}
	endpoint, err := repo.endpoint(provider.changeRequestSuffix())
	if err != nil {
		return nil, err
	}
	return &Publisher{
		service: s, connector: c, provider: provider, target: target,
		repo: repo, endpoint: endpoint, web: repo.web, project: repo.project,
	}, nil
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

func resolveForgeRepository(c Connector, provider forgeProvider, repository string, gitRemote, sshRemote bool) (forgeRepository, error) {
	base, _ := url.Parse(c.BaseURL)
	web, err := provider.resolveWebURL(base)
	if err != nil {
		return forgeRepository{}, err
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
	if err := provider.validateSegments(segments); err != nil {
		return forgeRepository{}, err
	}
	web.Path = webPrefix + project
	return forgeRepository{
		api:     *base,
		web:     web,
		project: project,
		path:    provider.repoAPIPath(project, segments),
	}, nil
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

func (p *Publisher) Provider() string { return p.provider.name() }
func (p *Publisher) Hint() string     { return p.provider.hint(p.target.Options) }

func (p *Publisher) request(ctx context.Context, action, method string, endpoint *url.URL, body []byte) ([]byte, error) {
	data, _, err := p.requestWithSecrets(ctx, action, method, endpoint, body)
	return data, err
}

func (p *Publisher) requestWithSecrets(ctx context.Context, action, method string, endpoint *url.URL, body []byte) ([]byte, map[string]string, error) {
	prep, err := p.service.prepare(p.connector.Name, action)
	if err != nil {
		return nil, nil, err
	}
	c, secrets := prep.connector, prep.secrets
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	data, err := doHTTP(ctx, c, secrets, method, endpoint, body)
	if err != nil {
		return nil, secrets, errors.New(redact(err.Error(), redactions(c, secrets)))
	}
	return data, secrets, nil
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
	if id := p.provider.resultID(result); id > 0 {
		return id, nil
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
	raw, suffix, caseInsensitive := p.provider.resultURLParts(result)
	u, err := url.Parse(raw)
	if err != nil || !sameOrigin(&p.web, u) || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("publication API returned an invalid PR/MR URL")
	}
	path, prefix := u.Path, p.web.Path+suffix
	if caseInsensitive {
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
	return p.provider.matches(item, p.project, p.target.Head, p.target.Base)
}

func (p *Publisher) Find(ctx context.Context) (string, error) {
	item, uri, err := p.findResult(ctx)
	if err != nil || item == nil {
		return "", err
	}
	p.last = item
	return uri, nil
}

func (p *Publisher) findResult(ctx context.Context) (*publicationResult, string, error) {
	ctx, cancel := context.WithTimeout(ctx, p.connector.timeout())
	defer cancel()
	query := p.provider.listQuery(p.project, p.target.Head, p.target.Base)
	for page := 1; page <= 20; page++ {
		endpoint := p.endpoint
		query.Set("page", strconv.Itoa(page))
		endpoint.RawQuery = query.Encode()
		data, err := p.request(ctx, findChangeRequest, http.MethodGet, &endpoint, nil)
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
func (p *Publisher) EnsureOpen(ctx context.Context, description string) (string, error) {
	if strings.TrimSpace(p.target.Title) == "" {
		return "", errors.New("publication requires a title")
	}
	if item, existing, err := p.findResult(ctx); err != nil || existing != "" {
		if item != nil {
			p.last = item
		}
		return existing, err
	}
	item, uri, err := p.create(ctx, description)
	if item != nil {
		p.last = item
	}
	return uri, err
}

// EnableAutoMerge enables provider auto-merge pinned to the pushed commit SHA.
func (p *Publisher) EnableAutoMerge(ctx context.Context, sha string) error {
	if !p.target.Options.AutoMerge {
		return nil
	}
	item := p.last
	if item == nil || (p.provider.name() == "github" && item.NodeID == "") {
		var err error
		item, _, err = p.findResult(ctx)
		if err != nil {
			return err
		}
		if item != nil {
			p.last = item
		}
	}
	if item == nil {
		return errors.New("cannot enable auto_merge: open PR/MR not found")
	}
	return p.provider.enableAutoMerge(ctx, p, *item, sha)
}

func (p *Publisher) resolveGitLabReviewers(ctx context.Context, usernames []string) ([]int, error) {
	ids := make([]int, 0, len(usernames))
	for _, username := range usernames {
		endpoint := p.repo.api
		if err := appendHTTPPath(&endpoint, "/users"); err != nil {
			return nil, err
		}
		endpoint.RawQuery = url.Values{"username": {username}}.Encode()
		data, err := p.request(ctx, findChangeRequest, http.MethodGet, &endpoint, nil)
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

func (p *Publisher) applyGitHubMetadata(ctx context.Context, result publicationResult) error {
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
		if _, err := p.request(ctx, createChangeRequest, http.MethodPost, &endpoint, encoded); err != nil {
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
		if _, err := p.request(ctx, createChangeRequest, http.MethodPost, &endpoint, encoded); err != nil {
			return err
		}
	}
	return nil
}

func (p *Publisher) create(ctx context.Context, description string) (*publicationResult, string, error) {
	body, err := p.provider.createBody(ctx, p, description)
	if err != nil {
		return nil, "", err
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, "", err
	}
	data, createErr := p.request(ctx, createChangeRequest, http.MethodPost, &p.endpoint, encoded)
	if createErr == nil {
		var result publicationResult
		if json.Unmarshal(data, &result) == nil {
			if !p.matches(result) {
				createErr = errors.New("publication API returned a mismatched PR/MR")
			} else if uri, err := p.resultURL(result); err == nil {
				if err := p.provider.postCreate(ctx, p, result); err != nil {
					return &result, uri, err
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
	if existing, uri, err := p.findResult(ctx); err == nil && existing != nil {
		if err := p.provider.postCreate(ctx, p, *existing); err != nil {
			return existing, uri, err
		}
		return existing, uri, nil
	}
	return nil, "", createErr
}
