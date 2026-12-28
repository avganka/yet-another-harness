package ext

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

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func TestLoadRejectsUnknownConnectorFields(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "connectors")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Typo: "deny_action" instead of "deny_actions" must fail loudly instead of weakening policy.
	writeTestFile(t, filepath.Join(dir, "typo.json"), `{
  "kind": "http",
  "base_url": "https://example.test",
  "roles": ["planner"],
  "deny_action": ["delete_*"]
}`, 0600)
	_, err := Load(home, "")
	requireError(t, err, "unknown field")
}

func TestUpdateSecretPreservesCommentsAndBlankLines(t *testing.T) {
	s := testService(t)
	store := filepath.Join(s.Home, "env.local")
	initial := "# Personal connector secrets\n\n# GitHub\nALPHA=\"old-value\"\n# GitLab\nBETA=\"keep-value\"\n"
	writeTestFile(t, store, initial, 0600)

	updated := "new-value"
	if err := UpdateSecret(s.Home, "ALPHA", &updated); err != nil {
		t.Fatal(err)
	}
	added := "third-value"
	if err := UpdateSecret(s.Home, "GAMMA", &added); err != nil {
		t.Fatal(err)
	}
	if err := UpdateSecret(s.Home, "BETA", nil); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(store)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Personal connector secrets\n\n# GitHub\nALPHA=\"new-value\"\n# GitLab\nGAMMA=\"third-value\"\n"
	if string(raw) != want {
		t.Fatalf("env.local content mismatch:\ngot:\n%s\nwant:\n%s", string(raw), want)
	}
}

func TestSecretPolicyRestrictsHostAndConnector(t *testing.T) {
	s := testService(t)
	setTestSecret(t, s, "API_TOKEN", "secret-policy-token")
	writeTestFile(t, filepath.Join(s.Home, "secrets-policy.json"), `{
  "API_TOKEN": {
    "hosts": ["api.allowed.test"],
    "connectors": ["allowed"]
  }
}`, 0600)

	allowed := Connector{Name: "allowed", ConnectorConfig: core.ConnectorConfig{
		Kind: "http", BaseURL: "https://api.allowed.test", Auth: &core.ConnectorAuth{Type: "bearer", Secret: "API_TOKEN"},
	}}
	if _, err := allowed.credentials(s.Home); err != nil {
		t.Fatalf("expected allowed connector/host to succeed: %v", err)
	}

	wrongConnector := allowed
	wrongConnector.Name = "other"
	_, err := wrongConnector.credentials(s.Home)
	requireError(t, err, `not allowed for connector "other"`)

	wrongHost := allowed
	wrongHost.BaseURL = "https://evil.example.test"
	_, err = wrongHost.credentials(s.Home)
	requireError(t, err, `not allowed for host "evil.example.test"`)

	execConn := Connector{Name: "allowed", ConnectorConfig: core.ConnectorConfig{
		Kind: "exec", Command: []string{"/bin/sh", "-c", "true"}, Secrets: []string{"API_TOKEN"},
	}}
	_, err = execConn.credentials(s.Home)
	requireError(t, err, `not allowed for host ""`)
}

func TestShortSecretDoesNotCorruptJSONAndStructuralSecretsRedacted(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`)
	// Short secret "id" must not corrupt JSON keys or values.
	out, err := redactSchema(schema, map[string]string{"SHORT": "id"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"id"`) {
		t.Fatalf("short secret corrupted schema JSON: %s", out)
	}

	// Undeclared structural secrets (known token formats, URL creds) are masked by core.RedactWithSecrets.
	leaked := "url=https://user:supersecretpass@host.test/repo token=ghp_123456789012345678901234567890123456"
	masked := redact(leaked, nil)
	if strings.Contains(masked, "supersecretpass") || strings.Contains(masked, "ghp_123456789012345678901234567890123456") {
		t.Fatalf("structural secrets were not redacted: %s", masked)
	}
}

func TestDoctorAllowsOtherRolesOutsideActiveFeatureButBlocksDuringReviewing(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	s := testService(t)
	builderConn := Connector{Name: "builder_api", ConnectorConfig: core.ConnectorConfig{
		Kind: "http", BaseURL: server.URL, Roles: []string{"builder"}, AllowActions: []string{"get_*"},
	}}
	reviewerConn := Connector{Name: "reviewer_api", ConnectorConfig: core.ConnectorConfig{
		Kind: "http", BaseURL: server.URL, Roles: []string{"reviewer"}, AllowActions: []string{"get_*"},
	}}
	s.Connectors[builderConn.Name] = builderConn
	s.Connectors[reviewerConn.Name] = reviewerConn

	// Outside an active feature, doctor should succeed for both builder-only and reviewer-only connectors.
	if err := s.Doctor(ctx, builderConn.Name); err != nil {
		t.Fatalf("doctor on builder-only connector outside feature failed: %v", err)
	}
	if err := s.Doctor(ctx, reviewerConn.Name); err != nil {
		t.Fatalf("doctor on reviewer-only connector outside feature failed: %v", err)
	}

	// During reviewing stage, doctor must block non-reviewer connectors.
	writeTestFile(t, filepath.Join(s.GitDir, "agent-flow-feat.json"), `{"stage":"reviewing"}`, 0600)
	err := s.Doctor(ctx, builderConn.Name)
	requireError(t, err, "FORBIDDEN")
	if err := s.Doctor(ctx, reviewerConn.Name); err != nil {
		t.Fatalf("doctor on reviewer connector during reviewing failed: %v", err)
	}
}

func TestMCPIsErrorPreservesStandardCodesAndRedactsDetails(t *testing.T) {
	cases := []struct {
		name      string
		toolText  string
		wantErr   string
		forbidStr string
	}{
		{
			name:     "auth_expired",
			toolText: "AUTH_EXPIRED: session expired for test-mcp-token",
			wantErr:  "AUTH_EXPIRED",
		},
		{
			name:     "forbidden",
			toolText: "FORBIDDEN: access denied",
			wantErr:  "FORBIDDEN",
		},
		{
			name:      "detail_redacted",
			toolText:  "upstream boom with test-mcp-token\nline2",
			wantErr:   "MCP tool reported failure: upstream boom with [REDACTED] line2",
			forbidStr: "test-mcp-token",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req rpcRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					w.WriteHeader(400)
					return
				}
				if req.ID == 0 {
					w.WriteHeader(http.StatusAccepted)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				var res any
				if req.Method == "tools/call" {
					res = map[string]any{
						"isError": true,
						"content": []map[string]string{{"type": "text", "text": tc.toolText}},
					}
				} else {
					res = mockRPC(req)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
			}))
			defer server.Close()

			s := testService(t)
			c := Connector{Name: "mcp_err", ConnectorConfig: core.ConnectorConfig{
				Kind: "mcp", Transport: "http", BaseURL: server.URL,
				Auth:         &core.ConnectorAuth{Type: "bearer", Secret: "TOKEN"},
				Roles:        []string{"planner"},
				AllowActions: []string{"get_*"},
			}}
			s.Connectors[c.Name] = c
			setTestSecret(t, s, "TOKEN", "test-mcp-token")

			_, err := s.Call(context.Background(), c.Name, "get_item", emptyArgs, "")
			requireError(t, err, tc.wantErr)
			if tc.forbidStr != "" && strings.Contains(err.Error(), tc.forbidStr) {
				t.Fatalf("secret leaked in MCP error: %v", err)
			}
		})
	}
}

func TestEnableAutoMergeReusesCachedResultAndRedactsGraphQLError(t *testing.T) {
	ctx := context.Background()
	c, home := loadForgePreset(t, forgePresets[0]) // github
	var getCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		link := "http://" + r.Host + "/team/demo/pull/7"
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/repos/team/demo/pulls":
			getCalls.Add(1)
			fmt.Fprint(w, "[]")
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/repos/team/demo/pulls":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"html_url":%q,"number":7,"node_id":"PR_kwDO123","state":"open","head":{"ref":"feature/demo","repo":{"full_name":"team/demo"}},"base":{"ref":"main","repo":{"full_name":"team/demo"}}}`, link)
		case r.Method == http.MethodPost && r.URL.Path == "/api/graphql":
			fmt.Fprintf(w, `{"errors":[{"message":"cannot enable for %s\nwith newline"}]}`, presetToken)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
			w.WriteHeader(404)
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
		Options: core.PRConfig{AutoMerge: true},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pub.EnsureOpen(ctx, "body"); err != nil {
		t.Fatal(err)
	}
	err = pub.EnableAutoMerge(ctx, "deadbeef")
	requireError(t, err, "GitHub auto_merge failed: cannot enable for [REDACTED] with newline")
	if strings.Contains(err.Error(), presetToken) {
		t.Fatalf("GraphQL error leaked secret: %v", err)
	}
	if getCalls.Load() != 1 {
		t.Fatalf("expected 1 GET call (cached result reused by EnableAutoMerge), got %d", getCalls.Load())
	}
}
