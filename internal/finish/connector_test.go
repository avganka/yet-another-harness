package finish_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"yah/internal/core"
	"yah/internal/ext"
	"yah/internal/finish"
)

type publicationRemote struct {
	core.GitRunner
	url string
}

func (g publicationRemote) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if len(args) > 1 && args[0] == "remote" && args[1] == "get-url" {
		return g.url, nil
	}
	return g.GitRunner.Run(ctx, dir, args...)
}

func TestFinishViaPublicationConnector(t *testing.T) {
	for _, provider := range []string{"github", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			ctx := context.Background()
			main, wt, base, end, state, harness := setupAcceptedFeature(t)
			state.TargetBranch = "release/v3"
			remote := filepath.Join(t.TempDir(), "origin.git")
			git := harness.Git
			for _, args := range [][]string{{"init", "--bare", remote}, {"remote", "add", "origin", remote}, {"branch", "release/v3"}, {"push", "origin", "release/v3"}} {
				if _, err := git.Run(ctx, main, args...); err != nil {
					t.Fatal(err)
				}
			}
			home := t.TempDir()
			t.Setenv("YAH_HOME", home)
			t.Setenv("PATH", t.TempDir()+string(os.PathListSeparator)+os.Getenv("PATH"))
			prefix, endpoint, urlSuffix := "/api/v3", "/repos/team/app/pulls", "/pull/1"
			if provider == "gitlab" {
				prefix, endpoint, urlSuffix = "/api/v4", "/projects/team%2Fapp/merge_requests", "/-/merge_requests/1"
			}
			var posts atomic.Int32
			var reads atomic.Int32
			tokenHeader, tokenValue := "Authorization", "Bearer finish-test-token"
			if provider == "gitlab" {
				tokenHeader, tokenValue = "PRIVATE-TOKEN", "finish-test-token"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.EscapedPath() != prefix+endpoint || r.Header.Get(tokenHeader) != tokenValue {
					t.Error("unexpected connector endpoint or authentication")
					w.WriteHeader(400)
					return
				}
				url := "http://" + r.Host + "/team/app" + urlSuffix
				var obj string
				if provider == "github" {
					obj = fmt.Sprintf(`{"html_url":%q,"state":"open","head":{"ref":"feature/demo","repo":{"full_name":"team/app"}},"base":{"ref":"release/v3","repo":{"full_name":"team/app"}}}`, url)
				} else {
					obj = fmt.Sprintf(`{"web_url":%q,"state":"opened","source_branch":"feature/demo","target_branch":"release/v3","source_project_id":23,"target_project_id":23}`, url)
				}
				switch r.Method {
				case http.MethodGet:
					reads.Add(1)
					if provider == "gitlab" {
						if r.URL.Query().Get("source_branch") != "feature/demo" || r.URL.Query().Get("target_branch") != "release/v3" {
							t.Error("missing GitLab branch filters")
						}
					} else if r.URL.Query().Get("head") != "team:feature/demo" || r.URL.Query().Get("base") != "release/v3" {
						t.Error("missing GitHub branch filters")
					}
					if posts.Load() == 0 {
						fmt.Fprint(w, "[]")
					} else {
						fmt.Fprint(w, "["+obj+"]")
					}
				case http.MethodPost:
					posts.Add(1)
					if sha, err := git.Run(ctx, remote, "rev-parse", "refs/heads/feature/demo"); err != nil || sha != end {
						t.Errorf("listed branch was not pushed before POST: %q, %v", sha, err)
					}
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if provider == "gitlab" {
						if body["source_branch"] != "feature/demo" || body["target_branch"] != "release/v3" || body["description"] != "# Summary\nDone\n" {
							t.Errorf("wrong GitLab request: %v", body)
						}
						// The API applied the write but the response reports a failure.
						w.WriteHeader(503)
						return
					}
					if body["head"] != "feature/demo" || body["base"] != "release/v3" || body["body"] != "# Summary\nDone\n" {
						t.Errorf("wrong GitHub request: %v", body)
					}
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, obj)
				default:
					t.Errorf("unexpected publication method %s", r.Method)
					w.WriteHeader(405)
				}
			}))
			defer server.Close()
			serverURL := server.URL
			harness.Git = publicationRemote{GitRunner: git, url: serverURL + "/team/app.git"}
			harness.Config.Git = &core.GitConfig{FinishMode: "pr", PushPolicy: "feature-only",
				PR: &core.PRConfig{Connector: provider},
			}
			defaults, err := os.ReadFile(filepath.Join("..", "..", "examples", "connectors", provider+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var config core.ConnectorConfig
			if err := json.Unmarshal(defaults, &config); err != nil {
				t.Fatal(err)
			}
			connectorDir := filepath.Join(home, "connectors")
			if err := os.Mkdir(connectorDir, 0700); err != nil {
				t.Fatal(err)
			}
			config.BaseURL = serverURL + prefix
			config.AllowedHosts = []string{server.Listener.Addr().String()}
			config.Permissions.Write = false
			writeConfig := func() {
				t.Helper()
				data, err := json.Marshal(config)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(connectorDir, provider+".json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeConfig()
			harness.Config.Git.PushPolicy = "deny"
			if _, err := finish.Plan(ctx, harness, "demo", state); err == nil || !strings.Contains(err.Error(), "push_policy") {
				t.Fatalf("push policy was ignored: %v", err)
			}
			harness.Config.Git.PushPolicy = "feature-only"
			for _, blocked := range []string{"feature/demo", "release/v3"} {
				harness.Config.Git.Branches = map[string]core.BranchConfig{"blocked": {Branch: blocked, Push: "deny", Protected: new(bool)}}
				if _, err := finish.Plan(ctx, harness, "demo", state); err == nil || !strings.Contains(err.Error(), "push_policy") {
					t.Fatalf("ignored deny on %s: %v", blocked, err)
				}
			}
			harness.Config.Git.Branches = nil
			harness.Config.Git.PR.Connector = ""
			if _, err := finish.Plan(ctx, harness, "demo", state); err == nil || !strings.Contains(err.Error(), "git.pr.connector") {
				t.Fatalf("plan without publication connector accepted: %v", err)
			}
			harness.Config.Git.PR.Connector = provider
			if _, err := finish.Plan(ctx, harness, "demo", state); err == nil || !strings.Contains(err.Error(), "publication requires") {
				t.Fatalf("read-only plan accepted: %v", err)
			}
			config.Permissions.Write = true
			writeConfig()
			plan, err := finish.Plan(ctx, harness, "demo", state)
			if err != nil {
				t.Fatal(err)
			}
			fp, err := finish.Fingerprint(plan)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := finish.Merge(ctx, harness, "demo", state, fp); err == nil || !strings.Contains(err.Error(), "MISSING_SECRET") {
				t.Fatalf("missing credentials not reported: %v", err)
			}
			if _, err := git.Run(ctx, remote, "rev-parse", "--verify", "refs/heads/feature/demo"); err == nil {
				t.Fatal("branch pushed before credential preflight")
			}
			secret := "finish-test-token"
			if err := ext.UpdateSecret(home, config.Auth.Secret, &secret); err != nil {
				t.Fatal(err)
			}
			config.TimeoutSeconds = 22
			writeConfig()
			if _, err := finish.Merge(ctx, harness, "demo", state, fp); err == nil || !strings.Contains(err.Error(), "План изменился") {
				t.Fatalf("stale plan accepted: %v", err)
			}
			config.TimeoutSeconds = 0
			writeConfig()
			for i := 0; i < 2; i++ {
				out, err := finish.Merge(ctx, harness, "demo", state, fp)
				if err != nil {
					t.Fatal(err)
				}
				if got := out["pr_urls"].(map[string]string)["repo"]; got != serverURL+"/team/app"+urlSuffix {
					t.Fatalf("wrong publication URL: %q", got)
				}
			}
			if posts.Load() != 1 || reads.Load() < 2 {
				t.Fatalf("unexpected reads=%d writes=%d", reads.Load(), posts.Load())
			}
			mainHead, _ := git.Run(ctx, main, "rev-parse", "HEAD")
			featureHead, _ := git.Run(ctx, wt, "rev-parse", "HEAD")
			if mainHead != base || featureHead != end {
				t.Fatalf("unexpected local refs: main=%s feature=%s", mainHead, featureHead)
			}
		})
	}
}

func TestFinishSSHRemoteWithNonStandardPort(t *testing.T) {
	ctx := context.Background()
	main, _, _, _, state, harness := setupAcceptedFeature(t)
	remote := filepath.Join(t.TempDir(), "origin.git")
	git := harness.Git
	for _, args := range [][]string{{"init", "--bare", remote}, {"remote", "add", "origin", remote}, {"push", "origin", "main"}} {
		if _, err := git.Run(ctx, main, args...); err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	t.Setenv("YAH_HOME", home)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "[]")
	}))
	defer server.Close()
	// SSH remote on 127.0.0.1:2222 while HTTP API runs on server's ephemeral port.
	harness.Git = publicationRemote{GitRunner: git, url: "ssh://git@127.0.0.1:2222/team/app.git"}
	harness.Config.Git = &core.GitConfig{
		FinishMode: "pr", PushPolicy: "feature-only",
		PR: &core.PRConfig{Connector: "gitlab"},
	}
	defaults, err := os.ReadFile(filepath.Join("..", "..", "examples", "connectors", "gitlab.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config core.ConnectorConfig
	if err := json.Unmarshal(defaults, &config); err != nil {
		t.Fatal(err)
	}
	config.BaseURL = server.URL + "/api/v4"
	config.AllowedHosts = []string{server.Listener.Addr().String()}
	config.Permissions.Write = true
	connectorDir := filepath.Join(home, "connectors")
	if err := os.MkdirAll(connectorDir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(connectorDir, "gitlab.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := finish.Plan(ctx, harness, "demo", state); err != nil {
		t.Fatalf("SSH remote with non-standard HTTP port should plan cleanly: %v", err)
	}
}
