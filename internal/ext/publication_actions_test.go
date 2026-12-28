package ext

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func TestDefaultPublicationActions(t *testing.T) {
	for _, preset := range forgePresets {
		t.Run(preset.name, func(t *testing.T) {
			ctx := context.Background()
			c, home := loadForgePreset(t, preset)
			var posts atomic.Int32
			path, suffix, prefix := "/repos/team/demo/pulls", "/pull/1", "/api/v3"
			if preset.name == "gitlab" {
				path, suffix, prefix = "/projects/team%2Fdemo/merge_requests", "/-/merge_requests/1", "/api/v4"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.EscapedPath() != prefix+path || r.Header.Get(preset.header) != preset.value {
					t.Error("unexpected publication endpoint or authentication")
					w.WriteHeader(400)
					return
				}
				link := "http://" + r.Host + "/team/demo" + suffix
				var result string
				if preset.name == "github" {
					result = fmt.Sprintf(`{"html_url":%q,"state":"open","head":{"ref":"feature/demo","repo":{"full_name":"team/demo"}},"base":{"ref":"main","repo":{"full_name":"team/demo"}}}`, link)
				} else {
					result = fmt.Sprintf(`{"web_url":%q,"state":"opened","source_branch":"feature/demo","target_branch":"main","source_project_id":23,"target_project_id":23}`, link)
				}
				switch r.Method {
				case http.MethodGet:
					if posts.Load() == 0 {
						fmt.Fprint(w, "[]")
					} else {
						fmt.Fprint(w, "["+result+"]")
					}
				case http.MethodPost:
					posts.Add(1)
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if preset.name == "github" {
						if body["head"] != "feature/demo" || body["base"] != "main" || body["title"] != "Summary" || body["draft"] != true || body["body"] != "Details" {
							t.Errorf("unexpected GitHub publication body: %v", body)
						}
						w.WriteHeader(http.StatusCreated)
						fmt.Fprint(w, result)
					} else {
						if body["source_branch"] != "feature/demo" || body["target_branch"] != "main" || body["title"] != "Draft: Summary" || body["description"] != "Details" {
							t.Errorf("unexpected GitLab publication body: %v", body)
						}
						// The next lookup must reconcile this ambiguous POST without retrying it.
						w.WriteHeader(http.StatusServiceUnavailable)
					}
				default:
					t.Errorf("unexpected HTTP method %s", r.Method)
					w.WriteHeader(405)
				}
			}))
			defer server.Close()
			c.BaseURL = server.URL + prefix
			c.AllowedHosts = []string{server.Listener.Addr().String()}
			if err := c.validate(); err != nil {
				t.Fatal(err)
			}
			service := testService(t)
			service.Home = home
			service.Connectors[c.Name] = c
			setTestSecret(t, service, preset.tokenKey, presetToken)

			find := json.RawMessage(`{"repository":"team/demo","head":"feature/demo","base":"main"}`)
			create := json.RawMessage(`{"repository":"team/demo","head":"feature/demo","base":"main","title":"Summary","description":"Details","draft":true}`)
			check := func(action string, args json.RawMessage, want string) {
				t.Helper()
				data, err := service.Call(ctx, c.Name, action, args, "")
				if err != nil {
					t.Fatal(err)
				}
				var result struct {
					URL string `json:"url"`
				}
				var envelope output
				lines := strings.Split(string(data), "\n")
				if len(lines) < 3 {
					t.Fatalf("missing output envelope: %q", data)
				}
				if err := json.Unmarshal([]byte(lines[1]), &envelope); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(envelope.Data), &result); err != nil || result.URL != want {
					t.Fatalf("%s URL = %q, want %q (%v)", action, result.URL, want, err)
				}
			}
			check(findChangeRequest, find, "")
			readonly := c
			readonly.Permissions = &core.ConnectorPermissions{Read: true}
			service.Connectors[c.Name] = readonly
			_, err := service.Call(ctx, c.Name, createChangeRequest, create, "")
			requireError(t, err, "action denied")
			service.Connectors[c.Name] = c
			for i := 0; i < 2; i++ {
				check(createChangeRequest, create, server.URL+"/team/demo"+suffix)
			}
			check(findChangeRequest, find, server.URL+"/team/demo"+suffix)
			if posts.Load() != 1 {
				t.Fatalf("sent %d publication writes, want 1", posts.Load())
			}
		})
	}
}

func TestPublicationCreateRejectsMismatchedResult(t *testing.T) {
	ctx := context.Background()
	c, home := loadForgePreset(t, forgePresets[0]) // github
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			fmt.Fprint(w, "[]")
		case http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			// Valid URL for team/demo, but wrong state and branches.
			fmt.Fprintf(w, `{"html_url":"http://%s/team/demo/pull/9","state":"closed","head":{"ref":"other","repo":{"full_name":"team/demo"}},"base":{"ref":"main","repo":{"full_name":"team/demo"}}}`, r.Host)
		}
	}))
	defer server.Close()
	c.BaseURL = server.URL + "/api/v3"
	c.AllowedHosts = []string{server.Listener.Addr().String()}
	service := testService(t)
	service.Home = home
	service.Connectors[c.Name] = c
	setTestSecret(t, service, "GITHUB_TOKEN", presetToken)

	pub, err := newPublisher(service, c, PublicationTarget{
		Repository: "team/demo", Head: "feature/demo", Base: "main", Title: "Demo",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pub.EnsureOpen(ctx, "body")
	requireError(t, err, "mismatched PR/MR")
}

func TestPublicationSSHRemoteMatchesNonStandardHTTPSPort(t *testing.T) {
	c := Connector{
		Name: "gitlab",
		ConnectorConfig: core.ConnectorConfig{
			Kind:         "http",
			Publication:  "gitlab",
			BaseURL:      "https://git.corp.local:8443/api/v4",
			AllowedHosts: []string{"git.corp.local:8443"},
			AllowActions: []string{findChangeRequest, createChangeRequest},
			Permissions:  &core.ConnectorPermissions{Read: true, Write: true},
		},
	}
	if _, err := newPublisher(nil, c, PublicationTarget{
		Repository: "git.corp.local/team/app", SSHRemote: true, Head: "feat", Base: "main", Title: "T",
	}, true); err != nil {
		t.Fatalf("SSH remote on same host should match non-standard HTTPS port: %v", err)
	}
	if _, err := newPublisher(nil, c, PublicationTarget{
		Repository: "git.corp.local:9443/team/app", SSHRemote: false, Head: "feat", Base: "main", Title: "T",
	}, true); err == nil {
		t.Fatal("HTTPS remote with different port must be rejected")
	}
	if _, err := newPublisher(nil, c, PublicationTarget{
		Repository: "other.corp.local/team/app", SSHRemote: true, Head: "feat", Base: "main", Title: "T",
	}, true); err == nil {
		t.Fatal("SSH remote on different host must be rejected")
	}
}

func TestPublicationLabelsReviewersAndAutoMerge(t *testing.T) {
	for _, preset := range forgePresets {
		t.Run(preset.name, func(t *testing.T) {
			ctx := context.Background()
			c, home := loadForgePreset(t, preset)
			var gotLabels, gotReviewers, gotAutoMerge atomic.Bool
			var created atomic.Bool
			prefix := "/api/v3"
			if preset.name == "gitlab" {
				prefix = "/api/v4"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				link := "http://" + r.Host + "/team/demo/pull/7"
				if preset.name == "gitlab" {
					link = "http://" + r.Host + "/team/demo/-/merge_requests/7"
				}
				switch {
				case preset.name == "github" && r.Method == http.MethodGet && r.URL.Path == prefix+"/repos/team/demo/pulls":
					if !created.Load() {
						fmt.Fprint(w, "[]")
						return
					}
					fmt.Fprintf(w, `[{"html_url":%q,"number":7,"node_id":"PR_kwDO123","state":"open","head":{"ref":"feature/demo","repo":{"full_name":"team/demo"}},"base":{"ref":"main","repo":{"full_name":"team/demo"}}}]`, link)
				case preset.name == "github" && r.Method == http.MethodPost && r.URL.Path == prefix+"/repos/team/demo/pulls":
					created.Store(true)
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `{"html_url":%q,"number":7,"node_id":"PR_kwDO123","state":"open","head":{"ref":"feature/demo","repo":{"full_name":"team/demo"}},"base":{"ref":"main","repo":{"full_name":"team/demo"}}}`, link)
				case preset.name == "github" && r.Method == http.MethodPost && r.URL.Path == prefix+"/repos/team/demo/issues/7/labels":
					var body struct{ Labels []string `json:"labels"` }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Labels) != 1 || body.Labels[0] != "backend" {
						t.Errorf("unexpected GitHub labels body: %+v %v", body, err)
					}
					gotLabels.Store(true)
					fmt.Fprint(w, `[]`)
				case preset.name == "github" && r.Method == http.MethodPost && r.URL.Path == prefix+"/repos/team/demo/pulls/7/requested_reviewers":
					var body struct {
						Reviewers     []string `json:"reviewers"`
						TeamReviewers []string `json:"team_reviewers"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Reviewers) != 1 || body.Reviewers[0] != "alice" || len(body.TeamReviewers) != 1 || body.TeamReviewers[0] != "core" {
						t.Errorf("unexpected GitHub reviewers body: %+v %v", body, err)
					}
					gotReviewers.Store(true)
					fmt.Fprint(w, `{}`)
				case preset.name == "github" && r.Method == http.MethodPost && r.URL.Path == "/api/graphql":
					var body struct {
						Variables map[string]any `json:"variables"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
						body.Variables["pullRequestId"] != "PR_kwDO123" ||
						body.Variables["mergeMethod"] != "SQUASH" ||
						body.Variables["expectedHeadOid"] != "deadbeef" {
						t.Errorf("unexpected GitHub GraphQL auto_merge: %+v %v", body, err)
					}
					gotAutoMerge.Store(true)
					fmt.Fprint(w, `{"data":{"enablePullRequestAutoMerge":{"pullRequest":{"url":"`+link+`"}}}}`)

				case preset.name == "gitlab" && r.Method == http.MethodGet && r.URL.Path == prefix+"/users":
					if r.URL.Query().Get("username") == "alice" {
						fmt.Fprint(w, `[{"id":42,"username":"alice"}]`)
					} else {
						fmt.Fprint(w, `[]`)
					}
				case preset.name == "gitlab" && r.Method == http.MethodGet && r.URL.EscapedPath() == prefix+"/projects/team%2Fdemo/merge_requests":
					if !created.Load() {
						fmt.Fprint(w, "[]")
						return
					}
					fmt.Fprintf(w, `[{"web_url":%q,"iid":7,"state":"opened","source_branch":"feature/demo","target_branch":"main","source_project_id":23,"target_project_id":23}]`, link)
				case preset.name == "gitlab" && r.Method == http.MethodPost && r.URL.EscapedPath() == prefix+"/projects/team%2Fdemo/merge_requests":
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if body["labels"] != "backend" {
						t.Errorf("missing GitLab labels: %+v", body)
					}
					if ids, ok := body["reviewer_ids"].([]any); !ok || len(ids) != 1 || ids[0] != float64(42) {
						t.Errorf("missing GitLab reviewer_ids: %+v", body)
					}
					gotLabels.Store(true)
					gotReviewers.Store(true)
					created.Store(true)
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `{"web_url":%q,"iid":7,"state":"opened","source_branch":"feature/demo","target_branch":"main","source_project_id":23,"target_project_id":23}`, link)
				case preset.name == "gitlab" && r.Method == http.MethodPut && r.URL.EscapedPath() == prefix+"/projects/team%2Fdemo/merge_requests/7/merge":
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
						body["merge_when_pipeline_succeeds"] != true ||
						body["sha"] != "deadbeef" ||
						body["squash"] != true ||
						body["should_remove_source_branch"] != true {
						t.Errorf("unexpected GitLab auto_merge body: %+v %v", body, err)
					}
					gotAutoMerge.Store(true)
					fmt.Fprint(w, `{}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			c.BaseURL = server.URL + prefix
			c.AllowedHosts = []string{server.Listener.Addr().String()}
			service := testService(t)
			service.Home = home
			service.Connectors[c.Name] = c
			setTestSecret(t, service, preset.tokenKey, presetToken)

			reviewers := []string{"alice"}
			if preset.name == "github" {
				reviewers = []string{"alice", "org/core"}
			}
			pub, err := newPublisher(service, c, PublicationTarget{
				Repository: "team/demo", Head: "feature/demo", Base: "main", Title: "Summary",
				Options: core.PRConfig{
					Labels:       []string{"backend"},
					Reviewers:    reviewers,
					AutoMerge:    true,
					Squash:       true,
					DeleteBranch: true,
				},
			}, false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pub.EnsureOpen(ctx, "body"); err != nil {
				t.Fatal(err)
			}
			if err := pub.EnableAutoMerge(ctx, "deadbeef"); err != nil {
				t.Fatal(err)
			}
			if !gotLabels.Load() || !gotReviewers.Load() || !gotAutoMerge.Load() {
				t.Fatalf("missing options: labels=%t reviewers=%t auto_merge=%t", gotLabels.Load(), gotReviewers.Load(), gotAutoMerge.Load())
			}
		})
	}
}
