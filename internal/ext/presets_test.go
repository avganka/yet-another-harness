package ext

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

const presetToken = "connector-fixture-token"

type presetRequest struct {
	action string
	args   string
	path   string
	query  string
}

type forgePreset struct {
	name          string
	baseURL       string
	apiPrefix     string
	tokenKey      string
	header, value string
	calls         []presetRequest
}

var forgePresets = []forgePreset{
	{
		name: "github", baseURL: "https://api.github.com",
		tokenKey: "GITHUB_TOKEN", header: "Authorization", value: "Bearer " + presetToken,
		calls: []presetRequest{
			{"get_repository", `{"owner":"acme","repo":"demo"}`, "/repos/acme/demo", ""},
			{"list_issues", `{"owner":"acme","repo":"demo","page":2}`, "/repos/acme/demo/issues", "page=2&per_page=20&state=open"},
			{"get_issue", `{"owner":"acme","repo":"demo","number":17}`, "/repos/acme/demo/issues/17", ""},
			{"list_pull_requests", `{"owner":"acme","repo":"demo","page":2}`, "/repos/acme/demo/pulls", "page=2&per_page=20&state=open"},
			{"list_pipelines", `{"owner":"acme","repo":"demo","page":2}`, "/repos/acme/demo/actions/runs", "page=2&per_page=20"},
			{"get_pipeline", `{"owner":"acme","repo":"demo","run_id":42}`, "/repos/acme/demo/actions/runs/42", ""},
			{"get_pull_request", `{"owner":"acme","repo":"demo","number":19}`, "/repos/acme/demo/pulls/19", ""},
		},
	},
	{
		name: "gitlab", baseURL: "https://gitlab.com/api/v4", apiPrefix: "/api/v4",
		tokenKey: "GITLAB_TOKEN", header: "Private-Token", value: presetToken,
		calls: []presetRequest{
			{"get_repository", `{"project":145}`, "/api/v4/projects/145", ""},
			{"list_issues", `{"project":"acme/team/demo","page":2}`, "/api/v4/projects/acme%2Fteam%2Fdemo/issues", "page=2&per_page=20&scope=all&state=opened"},
			{"get_issue", `{"project":"acme/team/demo","number":17}`, "/api/v4/projects/acme%2Fteam%2Fdemo/issues/17", ""},
			{"list_merge_requests", `{"project":"acme/team/demo","page":2}`, "/api/v4/projects/acme%2Fteam%2Fdemo/merge_requests", "page=2&per_page=20&scope=all&state=opened"},
			{"list_pipelines", `{"project":"acme/team/demo","page":2}`, "/api/v4/projects/acme%2Fteam%2Fdemo/pipelines", "page=2&per_page=20"},
			{"get_pipeline", `{"project":145,"pipeline_id":42}`, "/api/v4/projects/145/pipelines/42", ""},
			{"get_merge_request", `{"project":"acme/team/demo","number":19}`, "/api/v4/projects/acme%2Fteam%2Fdemo/merge_requests/19", ""},
		},
	},
}

func loadForgePreset(tb testing.TB, preset forgePreset) (Connector, string) {
	tb.Helper()
	file := preset.name + ".json"
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "connectors", file))
	if err != nil {
		tb.Fatal(err)
	}
	home := tb.TempDir()
	dir := filepath.Join(home, "connectors")
	if err := os.Mkdir(dir, 0700); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), data, 0600); err != nil {
		tb.Fatal(err)
	}
	connectors, err := Load(home, "")
	if err != nil {
		tb.Fatal(err)
	}
	c, ok := connectors[preset.name]
	if !ok {
		tb.Fatalf("preset %q is missing", preset.name)
	}
	return c, home
}

func (preset forgePreset) withTestServer(c Connector, serverURL string) Connector {
	c.BaseURL = serverURL + preset.apiPrefix
	host, _ := url.Parse(serverURL)
	c.AllowedHosts = []string{host.Host}
	return c
}

func TestForgePresets(t *testing.T) {
	for _, preset := range forgePresets {
		t.Run(preset.name, func(t *testing.T) {
			ctx := context.Background()
			c, home := loadForgePreset(t, preset)
			base, _ := url.Parse(preset.baseURL)
			if c.BaseURL != preset.baseURL || len(c.AllowedHosts) != 1 || c.AllowedHosts[0] != base.Host ||
				c.Kind != "http" || c.Auth == nil || c.Auth.Secret != preset.tokenKey {
				t.Fatalf("unexpected preset routing or authentication: %+v", c)
			}
			allowed := make(map[string]bool)
			for _, call := range preset.calls {
				allowed[call.action] = true
			}
			if len(c.Actions) != len(allowed) {
				t.Fatalf("unexpected HTTP action count: %d", len(c.Actions))
			}
			allowed[findChangeRequest], allowed[createChangeRequest], allowed[createTag] = true, true, true
			if c.Publication != preset.name || !c.grantsRead() || !c.grantsWrite() {
				t.Fatal("default connector must support read and publication")
			}
			for _, action := range c.AllowActions {
				if !allowed[action] {
					t.Fatalf("unexpected allow_actions entry %q", action)
				}
			}
			requests := make(chan string, 16)
			var connections atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get(preset.header) != preset.value {
					t.Error("unexpected request method or authentication")
				}
				requests <- r.URL.RequestURI()
				if strings.Contains(r.URL.Path, "/pipelines") || strings.Contains(r.URL.Path, "/actions/runs") {
					fmt.Fprintf(w, `{"id":42,"status":"success","title":%q}`, presetToken)
					return
				}
				fmt.Fprintf(w, `{"title":%q}`, presetToken)
			}))
			server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					connections.Add(1)
				}
			}
			server.Start()
			defer server.Close()
			c = preset.withTestServer(c, server.URL)
			service := testService(t)
			service.Home = home
			service.Connectors[c.Name] = c
			_, err := service.Call(ctx, c.Name, preset.calls[0].action, json.RawMessage(preset.calls[0].args), "")
			requireError(t, err, "MISSING_SECRET")
			setTestSecret(t, service, preset.tokenKey, presetToken)
			tools, err := service.Actions(ctx, c.Name)
			if err != nil || len(tools) != len(allowed) {
				t.Fatal(tools, err)
			}
			for _, tool := range tools {
				if isForgeAction(tool.Name) {
					if !strings.Contains(string(tool.InputSchema), `"repository"`) {
						t.Errorf("%s: expected repository in the schema", tool.Name)
					}
					continue
				}
				var args map[string]json.RawMessage
				for _, call := range preset.calls {
					if call.action == tool.Name {
						if err := json.Unmarshal([]byte(call.args), &args); err != nil {
							t.Fatal(err)
						}
						break
					}
				}
				var schema struct {
					Required []string `json:"required"`
				}
				if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || len(args) != len(schema.Required) {
					t.Fatalf("%s: wrong schema %s: %v", tool.Name, tool.InputSchema, err)
				}
				for key := range args {
					if !slices.Contains(schema.Required, key) {
						t.Errorf("%s: missing parameter %q in schema", tool.Name, key)
					}
				}
			}
			if err := service.Doctor(ctx, c.Name); err != nil {
				t.Fatal(err)
			}
			for _, call := range preset.calls {
				data, err := service.Call(ctx, c.Name, call.action, json.RawMessage(call.args), "")
				if err != nil {
					t.Fatalf("%s: %v", call.action, err)
				}
				if !strings.Contains(string(data), "[REDACTED]") || strings.Contains(string(data), presetToken) {
					t.Fatal("response credential was not masked")
				}
				if (call.action == "list_pipelines" || call.action == "get_pipeline") && !strings.Contains(string(data), "success") {
					t.Errorf("%s: pipeline status missing from response", call.action)
				}
			}
			for _, action := range []string{"create_issue", "merge", "delete_repository"} {
				_, err := service.Call(ctx, c.Name, action, emptyArgs, "")
				requireError(t, err, "FORBIDDEN")
			}
			_, err = service.Call(ctx, c.Name, preset.calls[1].action, emptyArgs, "")
			requireError(t, err, "missing or non-scalar HTTP parameter")
			state := filepath.Join(service.GitDir, "agent-flow-feature.json")
			writeTestFile(t, state, `{"stage":"reviewing"}`, 0600)
			first := preset.calls[0]
			_, err = service.Call(ctx, c.Name, first.action, json.RawMessage(first.args), "")
			requireError(t, err, "current flow stage")
			if err := os.Remove(state); err != nil {
				t.Fatal(err)
			}
			c.Project = true
			service.Connectors[c.Name] = c
			_, err = service.Call(ctx, c.Name, first.action, json.RawMessage(first.args), "")
			requireError(t, err, "needs fresh trust")
			close(requests)
			want := []string{preset.apiPrefix + "/user"}
			for _, call := range preset.calls {
				target := call.path
				if call.query != "" {
					target += "?" + call.query
				}
				want = append(want, target)
			}
			var received []string
			for r := range requests {
				received = append(received, r)
			}
			if len(received) != len(want) {
				t.Fatalf("requests = %v, want %v", received, want)
			}
			for i := range want {
				if received[i] != want[i] {
					t.Errorf("request %d = %q, want %q", i, received[i], want[i])
				}
			}
			if got := connections.Load(); got != 1 {
				t.Errorf("HTTP connections = %d, want 1 reused connection", got)
			}
		})
	}
}

func TestHTTPHealthPathValidation(t *testing.T) {
	c, _ := loadForgePreset(t, forgePresets[0])
	for _, path := range []string{"https://example.invalid/user", "//example.invalid/user", "/{account}", "/user?param=1", "/../user", "/%2E%2E/user"} {
		c.HealthPath = path
		requireError(t, c.validate(), "health_path")
	}
	c.HealthPath = "/user"
	c.HealthCommand = []string{"true"}
	requireError(t, c.validate(), "health_path")
}

func BenchmarkForgePresets(b *testing.B) {
	for _, preset := range forgePresets {
		b.Run(preset.name, func(b *testing.B) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get(preset.header) != preset.value {
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(`{"number":19,"title":"Review the documentation","state":"open"}`))
			}))
			defer server.Close()
			call := preset.calls[len(preset.calls)-1]
			runForgeBenchmark(b, preset, server.URL, call.action, json.RawMessage(call.args))
		})
	}
}
