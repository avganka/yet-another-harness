package ext

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func mockRPC(req rpcRequest) any {
	switch req.Method {
	case "initialize":
		return map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{"tools": map[string]any{}}}
	case "tools/list":
		return map[string]any{"tools": []Tool{
			{Name: "get_item", Description: "get test-mcp-token", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`)},
			{Name: "delete_item", InputSchema: json.RawMessage(`{"type":"object"}`)},
		}}
	case "tools/call":
		return map[string]any{"content": []map[string]string{{"type": "text", "text": "result test-mcp-token"}}}
	default:
		return nil
	}
}

func testResponse(req rpcRequest) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": mockRPC(req)}
}

func TestMCPHelperProcess(t *testing.T) {
	if !slices.Contains(os.Args, "connector-test-child") {
		return
	}
	pingAndBatch := slices.Contains(os.Args, "ping-and-batch")
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var req rpcRequest
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(3)
		}
		if req.ID == 0 {
			continue
		}
		if pingAndBatch && req.Method == "tools/list" {
			if encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": "srv-ping-1", "method": "ping"}) != nil {
				os.Exit(5)
			}
			if !scanner.Scan() {
				os.Exit(6)
			}
			var pong rpcResponse
			if json.Unmarshal(scanner.Bytes(), &pong) != nil || string(pong.ID) != `"srv-ping-1"` {
				os.Exit(7)
			}
			if encoder.Encode([]any{
				map[string]any{"jsonrpc": "2.0", "method": "notifications/message"},
				testResponse(req),
			}) != nil {
				os.Exit(8)
			}
			continue
		}
		if encoder.Encode(testResponse(req)) != nil {
			os.Exit(4)
		}
	}
	os.Exit(0)
}

func mcpConnector() Connector {
	return Connector{Name: "bridge", Project: true, ConnectorConfig: core.ConnectorConfig{
		Kind: "mcp", Roles: []string{"planner"}, AllowActions: []string{"get_*"},
		Secrets: []string{"TOKEN"}, TimeoutSeconds: 3,
	}}
}

func testMCPCall(t *testing.T, s *Service, c Connector) {
	t.Helper()
	ctx := context.Background()
	_, err := s.Actions(ctx, c.Name)
	requireError(t, err, "needs fresh trust")
	setTestSecret(t, s, "TOKEN", "test-mcp-token")
	trustTest(t, s, c.Name)
	tools, err := s.Actions(ctx, c.Name)
	if err != nil || len(tools) != 1 || tools[0].Name != "get_item" || tools[0].Description != "get [REDACTED]" {
		t.Fatal(tools, err)
	}
	cached, err := s.Actions(ctx, c.Name)
	if err != nil || len(cached) != 1 || cached[0].Description != tools[0].Description {
		t.Fatal(cached, err)
	}
	data, err := s.Call(ctx, c.Name, "get_item", json.RawMessage(`{"id":"one"}`), "")
	if err != nil || !strings.Contains(string(data), "result [REDACTED]") {
		t.Fatal(string(data), err)
	}
	_, err = s.Call(ctx, c.Name, "delete_item", emptyArgs, "")
	requireError(t, err, "FORBIDDEN")
}

func TestStdioMCP(t *testing.T) {
	s := testService(t)
	c := mcpConnector()
	c.Transport = "stdio"
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c.Command = []string{binary, "-test.run=^TestMCPHelperProcess$", "--", "connector-test-child"}
	s.Connectors[c.Name] = c
	testMCPCall(t, s, c)
}

func TestStreamableHTTPMCPAndCache(t *testing.T) {
	var lists, closed atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-mcp-token" {
			t.Error("missing MCP auth")
		}
		if r.Method == http.MethodDelete {
			if r.Header.Get("Mcp-Session-Id") != "test-session" {
				t.Error("missing session on delete")
			}
			closed.Add(1)
			w.WriteHeader(204)
			return
		}
		var req rpcRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Method == "initialize" {
			w.Header().Set("Mcp-Session-Id", "test-session")
		} else if r.Header.Get("Mcp-Session-Id") != "test-session" || r.Header.Get("MCP-Protocol-Version") != "2025-03-26" {
			t.Error("missing MCP session or protocol header")
		}
		if req.ID == 0 {
			w.WriteHeader(202)
			return
		}
		if req.Method == "tools/list" {
			lists.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			payload, _ := json.Marshal(testResponse(req))
			fmt.Fprintf(w, ": heartbeat\n\nevent: message\ndata: %s\n\n", payload)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(testResponse(req))
	}))
	defer server.Close()
	s := testService(t)
	c := mcpConnector()
	c.Transport = "http"
	c.BaseURL = server.URL + "/mcp"
	c.Auth = &core.ConnectorAuth{Type: "bearer", Secret: "TOKEN"}
	s.Connectors[c.Name] = c
	testMCPCall(t, s, c)
	if lists.Load() != 1 || closed.Load() != 2 {
		t.Fatalf("MCP lists=%d closes=%d", lists.Load(), closed.Load())
	}
	cache, err := filepath.Glob(filepath.Join(s.Home, "mcp-tools", "*.json"))
	if err != nil || len(cache) != 1 {
		t.Fatal(cache, err)
	}
	data, err := os.ReadFile(cache[0])
	if err != nil || strings.Contains(string(data), "test-mcp-token") {
		t.Fatal("cache contains secret or is unreadable", err)
	}
	stale := time.Now().Add(-mcpToolsTTL - time.Second)
	if err := os.Chtimes(cache[0], stale, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Actions(context.Background(), c.Name); err != nil {
		t.Fatal(err)
	}
	if lists.Load() != 2 {
		t.Fatal("expired cache used")
	}
}

func TestLegacySSEMCP(t *testing.T) {
	messages := make(chan rpcRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			fmt.Fprint(w, "event: endpoint\ndata: /message\n\n")
			flusher.Flush()
			for {
				select {
				case req := <-messages:
					data, _ := json.Marshal(testResponse(req))
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
					flusher.Flush()
				case <-r.Context().Done():
					return
				}
			}
		}
		if r.URL.Path != "/message" {
			t.Error("wrong SSE message endpoint")
		}
		var req rpcRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("bad request")
			return
		}
		if req.ID != 0 {
			messages <- req
		}
		w.WriteHeader(202)
	}))
	defer server.Close()
	s := testService(t)
	c := mcpConnector()
	c.Transport = "sse"
	c.BaseURL = server.URL + "/sse"
	s.Connectors[c.Name] = c
	testMCPCall(t, s, c)
}

func TestMCPRejectsCrossOriginSSE(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: endpoint\ndata: https://elsewhere.test/message\n\n")
	}))
	defer server.Close()
	s := testService(t)
	c := mcpConnector()
	c.Transport = "sse"
	c.BaseURL = server.URL
	s.Connectors[c.Name] = c
	setTestSecret(t, s, "TOKEN", "test-mcp-token")
	trustTest(t, s, c.Name)
	_, err := s.Actions(context.Background(), c.Name)
	requireError(t, err, "endpoint changed origin")
}

func TestMCPRejectsUnexpectedReplyAndUnsupportedProtocol(t *testing.T) {
	for _, test := range []struct {
		name, response, want string
	}{
		{"wrong ID", `{"jsonrpc":"2.0","id":9,"result":{}}`, "unexpected MCP response ID"},
		{"unsupported version", `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"unknown"}}`, "unsupported MCP protocol"},
		{"rpc error", `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"test-mcp-token"}}`, "-32601"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, test.response)
			}))
			defer server.Close()
			s := testService(t)
			c := mcpConnector()
			c.Project = false
			c.Transport = "http"
			c.BaseURL = server.URL
			s.Connectors[c.Name] = c
			setTestSecret(t, s, "TOKEN", "test-mcp-token")
			err := s.Doctor(context.Background(), c.Name)
			requireError(t, err, test.want)
			if strings.Contains(err.Error(), "test-mcp-token") {
				t.Fatal("RPC body leaked into error")
			}
		})
	}
}

func TestMCPHandlesServerPingAndBatches(t *testing.T) {
	t.Run("stdio ping and batch", func(t *testing.T) {
		s := testService(t)
		c := mcpConnector()
		c.Project = false
		c.Transport = "stdio"
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		c.Command = []string{binary, "-test.run=^TestMCPHelperProcess$", "--", "connector-test-child", "ping-and-batch"}
		s.Connectors[c.Name] = c
		setTestSecret(t, s, "TOKEN", "test-mcp-token")
		tools, err := s.Actions(context.Background(), c.Name)
		if err != nil || len(tools) != 1 || tools[0].Name != "get_item" {
			t.Fatalf("stdio ping/batch failed: %+v %v", tools, err)
		}
	})

	t.Run("http ping and batch", func(t *testing.T) {
		var pingReplied atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				w.WriteHeader(204)
				return
			}
			var msg rpcMessage
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Error(err)
				return
			}
			if msg.Method == "" && string(msg.ID) == `"srv-ping"` {
				pingReplied.Store(true)
				w.WriteHeader(202)
				return
			}
			var req rpcRequest
			req.Method = msg.Method
			_ = json.Unmarshal(msg.ID, &req.ID)
			if req.ID == 0 {
				w.WriteHeader(202)
				return
			}
			if req.Method == "tools/list" {
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":\"srv-ping\",\"method\":\"ping\"}\n\n")
				flusher.Flush()
				batch, _ := json.Marshal([]any{
					map[string]any{"jsonrpc": "2.0", "method": "notifications/message"},
					testResponse(req),
				})
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", batch)
				flusher.Flush()
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]any{testResponse(req)})
		}))
		defer server.Close()
		s := testService(t)
		c := mcpConnector()
		c.Project = false
		c.Transport = "http"
		c.BaseURL = server.URL
		s.Connectors[c.Name] = c
		setTestSecret(t, s, "TOKEN", "test-mcp-token")
		tools, err := s.Actions(context.Background(), c.Name)
		if err != nil || len(tools) != 1 || tools[0].Name != "get_item" {
			t.Fatalf("http ping/batch failed: %+v %v", tools, err)
		}
		if !pingReplied.Load() {
			t.Fatal("client did not respond to server ping")
		}
	})
}
