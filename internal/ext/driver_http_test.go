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

func TestHTTPTrustAuthenticationRetryAndIsolation(t *testing.T) {
	for _, kind := range []string{"bearer", "basic", "header"} {
		t.Run(kind, func(t *testing.T) {
			const token = "unique-test-token"
			var requests atomic.Int32
			var redirected atomic.Bool
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Store(true) }))
			defer other.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				switch kind {
				case "bearer":
					if r.Header.Get("Authorization") != "Bearer "+token {
						t.Error("missing bearer auth")
					}
				case "basic":
					u, p, ok := r.BasicAuth()
					if !ok || u != "test-user" || p != token {
						t.Error("missing basic auth")
					}
				case "header":
					if r.Header.Get("X-Example") != token {
						t.Error("missing custom auth")
					}
				}
				if r.URL.Path == "/base/redirect" {
					http.Redirect(w, r, other.URL, http.StatusFound)
					return
				}
				if r.URL.Path == "/base/denied" {
					w.WriteHeader(401)
					fmt.Fprint(w, token)
					return
				}
				if r.URL.EscapedPath() != "/base/items/a%2Fb" || r.URL.Query().Get("q") != "x&y=?" {
					t.Errorf("bad URL %s", r.URL)
				}
				if n == 1 {
					w.WriteHeader(503)
					return
				}
				fmt.Fprint(w, token+" "+r.Header.Get("Authorization"))
			}))
			defer server.Close()
			s := testService(t)
			setTestSecret(t, s, "TOKEN", token)
			setTestSecret(t, s, "USER_KEY", "test-user")
			auth := &core.ConnectorAuth{Type: kind, Secret: "TOKEN"}
			if kind == "basic" {
				auth.UsernameSecret = "USER_KEY"
			}
			if kind == "header" {
				auth.Header = "X-Example"
			}
			c := Connector{Name: "api", Project: true, ConnectorConfig: core.ConnectorConfig{
				Kind: "http", BaseURL: server.URL + "/base", Auth: auth, Roles: []string{"researcher"},
				AllowActions: []string{"get_*"}, Actions: map[string]core.ConnectorAction{
					"get_item":     {Path: "/items/{id}", Query: map[string]string{"q": "{q}"}},
					"get_redirect": {Path: "/redirect"}, "get_denied": {Path: "/denied"},
				},
			}}
			if err := c.validate(); err != nil {
				t.Fatal(err)
			}
			s.Connectors[c.Name] = c
			ctx := context.Background()
			args := json.RawMessage(`{"id":"a/b","q":"x&y=?"}`)
			_, err := s.Call(ctx, c.Name, "get_item", args, "")
			requireError(t, err, "needs fresh trust")
			if requests.Load() != 0 {
				t.Fatal("called untrusted endpoint")
			}
			trustTest(t, s, c.Name)
			data, err := s.Call(ctx, c.Name, "get_item", args, "")
			if err != nil || requests.Load() != 2 {
				t.Fatal(string(data), err, requests.Load())
			}
			if strings.Contains(string(data), token) || !strings.Contains(string(data), "[REDACTED]") {
				t.Fatal("credential was not masked")
			}
			_, err = s.Call(ctx, c.Name, "get_redirect", emptyArgs, "")
			requireError(t, err, "HTTP 302")
			if redirected.Load() {
				t.Fatal("followed redirect")
			}
			_, err = s.Call(ctx, c.Name, "get_denied", emptyArgs, "")
			requireError(t, err, "AUTH_EXPIRED")
			if strings.Contains(err.Error(), token) {
				t.Fatal("credential in error")
			}
			_, err = s.Call(ctx, c.Name, "get_item", json.RawMessage(`{"id":"..","q":"x"}`), "")
			requireError(t, err, "path segment")
			tools, err := s.Actions(ctx, c.Name)
			if err != nil || len(tools) != 3 || !strings.Contains(string(tools[1].InputSchema), `"id"`) {
				t.Fatal(tools, err)
			}
		})
	}
}

func TestHTTPBodyAndInvalidArguments(t *testing.T) {
	var received atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["text"] != "quoted \"input\"" {
			t.Errorf("bad request body: %v, %v", body, err)
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	s := testService(t)
	c := Connector{Name: "docs", ConnectorConfig: core.ConnectorConfig{
		Kind: "http", BaseURL: server.URL, Roles: []string{"planner"}, AllowActions: []string{"get*"},
		Actions: map[string]core.ConnectorAction{"get": {Method: "GET", Path: "/{id}", BodyTemplate: `{"text":"{text}"}`}},
	}}
	s.Connectors[c.Name] = c
	ctx := context.Background()
	for _, input := range []string{`null`, `[]`, `{"id":{}}`, `{"id":"record"}`} {
		if _, err := s.Call(ctx, c.Name, "get", json.RawMessage(input), ""); err == nil {
			t.Fatalf("accepted args %s", input)
		}
	}
	if received.Load() != 0 {
		t.Fatal("invalid arguments reached HTTP server")
	}
	if _, err := s.Call(ctx, c.Name, "get", json.RawMessage(`{"id":42,"text":"quoted \"input\""}`), ""); err != nil {
		t.Fatal(err)
	}
	if received.Load() != 1 {
		t.Fatal("expected a single request")
	}
	_, err := s.Call(ctx, c.Name, "get_missing", emptyArgs, "")
	requireError(t, err, "unknown HTTP action")
}
