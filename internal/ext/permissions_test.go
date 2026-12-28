package ext

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func TestHTTPReadWritePermissions(t *testing.T) {
	ctx := context.Background()
	service := testService(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == http.MethodPost {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["tag"] != "v1.0.0" {
				t.Errorf("unexpected POST body: %v, %v", body, err)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	c := Connector{Name: "source", Project: true, ConnectorConfig: core.ConnectorConfig{
		Kind: "http", BaseURL: server.URL, Roles: []string{"planner", "reviewer"},
		AllowActions: []string{"read", "write"},
		Actions: map[string]core.ConnectorAction{
			"read":  {Path: "/example"},
			"write": {Path: "/example", Method: "POST", BodyTemplate: `{"tag":"{tag}"}`},
		},
	}}
	requireError(t, c.validate(), "requires permissions.write")
	c.Permissions = &core.ConnectorPermissions{Write: true}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	service.Connectors[c.Name] = c
	args := json.RawMessage(`{"tag":"v1.0.0"}`)
	_, err := service.Call(ctx, c.Name, "read", emptyArgs, "")
	requireError(t, err, "FORBIDDEN")
	_, err = service.Call(ctx, c.Name, "write", args, "")
	requireError(t, err, "needs fresh trust")
	trustTest(t, service, c.Name)
	if err := service.Doctor(ctx, c.Name); err == nil {
		t.Fatal("write-only connector could run read health check")
	}
	state := filepath.Join(service.GitDir, "agent-flow-feature.json")
	writeTestFile(t, state, `{"stage":"reviewing"}`, 0600)
	_, err = service.Call(ctx, c.Name, "write", args, "")
	requireError(t, err, "unavailable during review")
	if calls.Load() != 0 {
		t.Fatal("denied requests reached server")
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	_, err = service.Call(ctx, c.Name, "write", args, "")
	requireError(t, err, "HTTP 503")
	if calls.Load() != 1 {
		t.Fatalf("write attempts = %d, want 1", calls.Load())
	}
}

func TestWriteClassificationForExecAndMCP(t *testing.T) {
	for _, kind := range []string{"exec", "mcp"} {
		c := Connector{ConnectorConfig: core.ConnectorConfig{Kind: kind, AllowActions: []string{"*"}, WriteActions: []string{"create_*"}}}
		if !c.allows("get_item") || c.allows("create_item") {
			t.Fatalf("%s: wrong legacy permissions", kind)
		}
		c.Permissions = &core.ConnectorPermissions{Read: true, Write: true}
		if !c.allows("create_item") {
			t.Fatalf("%s: enabled write action blocked", kind)
		}
		c.DenyActions = []string{"create_item"}
		if c.allows("create_item") {
			t.Fatalf("%s: write permission bypassed deny_actions", kind)
		}
	}
}
