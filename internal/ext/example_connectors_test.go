package ext

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func readExampleConnector(t *testing.T, name string) core.ConnectorConfig {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "connectors", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg core.ConnectorConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func installExampleConnector(t *testing.T, s *Service, name string, cfg core.ConnectorConfig) *Service {
	t.Helper()
	dir := filepath.Join(s.Home, "connectors")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, name+".json"), string(data), 0600)
	service, err := Open(context.Background(), s.Root, s.Home)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func TestTeleportExecExample(t *testing.T) {
	s := testService(t)
	cfg := readExampleConnector(t, "teleport")
	bin := t.TempDir()
	profile := filepath.Join(t.TempDir(), "teleport-profile")
	if err := os.Mkdir(profile, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(bin, "tsh"), `#!/bin/sh
if [ "$*" != 'status --client --format=json' ] || [ "${TELEPORT_HOME##*/}" != 'teleport-profile' ]; then
    exit 2
fi
if [ -f "$TELEPORT_HOME/expired" ]; then
    printf '%s\n' 'ERROR: Active profile expired.' >&2
    exit 1
fi
printf '%s\n' '{"active":{"username":"fixture-user"}}'
`, 0700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	script, err := filepath.Abs(filepath.Join("..", "..", "examples", "connectors", "teleport-status.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Command = []string{script, profile}
	cfg.HealthCommand = []string{script, profile}
	s = installExampleConnector(t, s, "teleport", cfg)
	ctx := context.Background()
	data, err := s.Call(ctx, "teleport", "get_status", emptyArgs, "")
	if err != nil || !strings.Contains(string(data), "fixture-user") {
		t.Fatal(string(data), err)
	}
	if err := s.Doctor(ctx, "teleport"); err != nil {
		t.Fatal(err)
	}
	_, err = s.Call(ctx, "teleport", "ssh", emptyArgs, "")
	requireError(t, err, "FORBIDDEN")
	writeTestFile(t, filepath.Join(profile, "expired"), "", 0600)
	_, err = s.Call(ctx, "teleport", "get_status", emptyArgs, "")
	requireError(t, err, "AUTH_EXPIRED")
}

func TestWikiMCPExample(t *testing.T) {
	const token = "wiki-mcp-fixture"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("unexpected wiki request or authentication")
			w.WriteHeader(400)
			return
		}
		var req rpcRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			result = mockRPC(req)
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result = map[string][]Tool{"tools": {
				{Name: "get_page", InputSchema: json.RawMessage(`{"type":"object"}`)},
				{Name: "search_pages", InputSchema: json.RawMessage(`{"type":"object"}`)},
				{Name: "delete_page", InputSchema: json.RawMessage(`{"type":"object"}`)},
			}}
		case "tools/call":
			params, ok := req.Params.(map[string]any)
			if !ok || params["name"] != "get_page" {
				t.Error("unexpected wiki MCP action")
				w.WriteHeader(400)
				return
			}
			result = map[string]any{"content": []map[string]string{{"type": "text", "text": "Wiki entry " + token}}}
		default:
			t.Errorf("unexpected MCP method %s", req.Method)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	s := testService(t)
	cfg := readExampleConnector(t, "wiki")
	cfg.BaseURL = server.URL + "/mcp"
	cfg.AllowedHosts = []string{server.Listener.Addr().String()}
	s = installExampleConnector(t, s, "wiki", cfg)
	ctx := context.Background()
	_, err := s.Actions(ctx, "wiki")
	requireError(t, err, "MISSING_SECRET")
	setTestSecret(t, s, "WIKI_TOKEN", token)
	tools, err := s.Actions(ctx, "wiki")
	if err != nil || len(tools) != 2 || tools[0].Name != "get_page" || tools[1].Name != "search_pages" {
		t.Fatal(tools, err)
	}
	out, err := s.Call(ctx, "wiki", "get_page", json.RawMessage(`{"id":"intro"}`), "")
	if err != nil || !strings.Contains(string(out), "Wiki entry [REDACTED]") || strings.Contains(string(out), token) {
		t.Fatal("wiki response failed or was not masked", err)
	}
	_, err = s.Call(ctx, "wiki", "delete_page", emptyArgs, "")
	requireError(t, err, "FORBIDDEN")
}
