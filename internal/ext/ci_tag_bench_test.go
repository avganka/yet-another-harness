package ext

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func runForgeBenchmark(b *testing.B, preset forgePreset, serverURL, action string, args json.RawMessage) {
	b.Helper()
	c, home := loadForgePreset(b, preset)
	c = preset.withTestServer(c, serverURL)
	token := presetToken
	if err := UpdateSecret(home, preset.tokenKey, &token); err != nil {
		b.Fatal(err)
	}
	root := b.TempDir()
	service := Service{Root: root, GitDir: root, Home: home, Connectors: map[string]Connector{c.Name: c}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := service.Call(b.Context(), c.Name, action, args, ""); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkForgeCIAndTags(b *testing.B) {
	for _, preset := range forgePresets {
		b.Run(preset.name, func(b *testing.B) {
			for _, call := range preset.calls {
				if call.action != "list_pipelines" && call.action != "get_pipeline" {
					continue
				}
				b.Run(call.action, func(b *testing.B) {
					benchmarkPipeline(b, preset, call)
				})
			}
			b.Run(createTag, func(b *testing.B) {
				benchmarkNewTag(b, preset)
			})
		})
	}
}

func benchmarkPipeline(b *testing.B, preset forgePreset, call presetRequest) {
	type pipeline struct {
		ID     int    `json:"id"`
		Status string `json:"status"`
		Head   string `json:"head_sha"`
		URL    string `json:"web_url"`
	}
	run := pipeline{
		ID: 42, Status: "success",
		Head: "1234567890123456789012345678901234567890", URL: "https://forge.example.test/acme/demo/42",
	}
	var result any = run
	if call.action == "list_pipelines" {
		list := make([]pipeline, 20)
		for i := range list {
			list[i] = run
			list[i].ID += i
		}
		result = list
		if preset.name == "github" {
			result = map[string]any{"total_count": len(list), "workflow_runs": list}
		}
	}
	data, err := json.Marshal(result)
	if err != nil {
		b.Fatal(err)
	}
	target := call.path
	if call.query != "" {
		target += "?" + call.query
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != target || r.Header.Get(preset.header) != preset.value {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write(data)
	}))
	defer server.Close()
	runForgeBenchmark(b, preset, server.URL, call.action, json.RawMessage(call.args))
}

func benchmarkNewTag(b *testing.B, preset forgePreset) {
	const (
		tag = "v1.0.0"
		sha = "1234567890123456789012345678901234567890"
	)
	apiPath, lookup, commit, create := "/repos/team/demo", "/git/ref/tags/", "/git/commits/", "/git/refs"
	createBody := map[string]string{"ref": "refs/tags/" + tag, "sha": sha}
	commitResponse := fmt.Sprintf(`{"sha":%q}`, sha)
	tagResponse := fmt.Sprintf(`{"ref":"refs/tags/%s","object":{"type":"commit","sha":%q}}`, tag, sha)
	if preset.name == "github" {
		preset.apiPrefix = "/api/v3"
	} else {
		apiPath, lookup, commit, create = "/projects/team%2Fdemo", "/repository/tags/", "/repository/commits/", "/repository/tags"
		createBody = map[string]string{"tag_name": tag, "ref": sha}
		commitResponse = fmt.Sprintf(`{"id":%q}`, sha)
		tagResponse = fmt.Sprintf(`{"name":%q,"commit":{"id":%q}}`, tag, sha)
	}
	base := preset.apiPrefix + apiPath
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(preset.header) != preset.value {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == base+lookup+tag:
			// Each iteration measures a fresh creation, including the missing-tag lookup.
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.EscapedPath() == base+commit+sha:
			_, _ = fmt.Fprint(w, commitResponse)
		case r.Method == http.MethodPost && r.URL.EscapedPath() == base+create:
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != len(createBody) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for key, value := range createBody {
				if body[key] != value {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, tagResponse)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	args := json.RawMessage(fmt.Sprintf(`{"repository":"team/demo","tag":%q,"sha":%q}`, tag, sha))
	runForgeBenchmark(b, preset, server.URL, createTag, args)
}
