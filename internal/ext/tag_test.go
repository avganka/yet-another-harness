package ext

import (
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

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func TestForgeCreateTag(t *testing.T) {
	const (
		sha      = "1234567890123456789012345678901234567890"
		otherSHA = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
		tag      = "release/v1.0.0"
	)
	for _, preset := range forgePresets {
		t.Run(preset.name, func(t *testing.T) {
			ctx := context.Background()
			c, home := loadForgePreset(t, preset)
			var posts, reads, commitChecks atomic.Int32
			repository, apiPath, getSuffix, postSuffix := "team/demo", "/repos/team/demo", "/git/ref/tags/", "/git/refs"
			apiPrefix, commitPath, commitField := "/api/v3", "/git/commits/", "sha"
			if preset.name == "gitlab" {
				apiPrefix, commitPath, commitField = "/api/v4", "/repository/commits/", "id"
				repository, apiPath = "team/nested/demo", "/projects/team%2Fnested%2Fdemo"
				getSuffix, postSuffix = "/repository/tags/", "/repository/tags"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(preset.header) != preset.value {
					t.Error("missing provider credential")
					w.WriteHeader(401)
					return
				}
				root := apiPrefix + apiPath
				if candidate, ok := strings.CutPrefix(r.URL.EscapedPath(), root+commitPath); ok && r.Method == http.MethodGet {
					commitChecks.Add(1)
					if candidate != sha {
						w.WriteHeader(404)
						return
					}
					fmt.Fprintf(w, `{%q:%q}`, commitField, sha)
					return
				}
				var result string
				if preset.name == "github" {
					result = fmt.Sprintf(`{"ref":"refs/tags/%s","object":{"type":"commit","sha":"%s"}}`, tag, sha)
				} else {
					result = fmt.Sprintf(`{"name":"%s","commit":{"id":"%s"}}`, tag, sha)
				}
				switch r.Method {
				case http.MethodGet:
					reads.Add(1)
					if r.URL.EscapedPath() != root+getSuffix+"release%2Fv1.0.0" {
						t.Errorf("unexpected tag lookup path: %s", r.URL)
					}
					if posts.Load() == 0 {
						w.WriteHeader(404)
						return
					}
				case http.MethodPost:
					posts.Add(1)
					if r.URL.EscapedPath() != root+postSuffix {
						t.Errorf("unexpected tag creation path: %s", r.URL)
					}
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if preset.name == "github" {
						if body["ref"] != "refs/tags/"+tag || body["sha"] != sha {
							t.Errorf("unexpected GitHub tag request: %v", body)
						}
						w.WriteHeader(201)
					} else {
						if body["tag_name"] != tag || body["ref"] != sha {
							t.Errorf("unexpected GitLab tag request: %v", body)
						}
						// The server stored the tag but failed to return its representation.
						w.WriteHeader(503)
						return
					}
				default:
					t.Errorf("unexpected method %s", r.Method)
					w.WriteHeader(405)
					return
				}
				fmt.Fprint(w, result)
			}))
			defer server.Close()
			c.BaseURL = server.URL + apiPrefix
			c.AllowedHosts = []string{server.Listener.Addr().String()}
			service := testService(t)
			service.Home = home
			setTestSecret(t, service, preset.tokenKey, presetToken)

			args := func(name, sha string) json.RawMessage {
				data, _ := json.Marshal(tagInput{Repository: repository, Name: name, SHA: sha})
				return data
			}
			readonly := c
			readonly.Permissions = &core.ConnectorPermissions{Read: true}
			service.Connectors[c.Name] = readonly
			_, err := service.Call(ctx, c.Name, createTag, args(tag, sha), "")
			requireError(t, err, "action denied")
			service.Connectors[c.Name] = c
			_, err = service.Call(ctx, c.Name, createTag, args(tag, "main"), "")
			requireError(t, err, "full 40-character commit SHA")
			_, err = service.Call(ctx, c.Name, createTag, args("../release", sha), "")
			requireError(t, err, "invalid Git tag name")
			writeOnly := c
			writeOnly.Permissions = &core.ConnectorPermissions{Write: true}
			service.Connectors[c.Name] = writeOnly
			_, err = service.Call(ctx, c.Name, createTag, args(tag, sha), "")
			requireError(t, err, "requires permissions.read")
			review := c
			review.Roles = append(slices.Clone(c.Roles), "reviewer")
			service.Connectors[c.Name] = review
			state := filepath.Join(service.GitDir, "agent-flow-review.json")
			writeTestFile(t, state, `{"stage":"reviewing"}`, 0600)
			_, err = service.Call(ctx, c.Name, createTag, args(tag, sha), "")
			requireError(t, err, "unavailable during review")
			if err := os.Remove(state); err != nil {
				t.Fatal(err)
			}
			service.Connectors[c.Name] = c
			if reads.Load() != 0 || posts.Load() != 0 {
				t.Fatal("invalid or denied tag request reached server")
			}

			_, err = service.Call(ctx, c.Name, createTag, args(tag, otherSHA), "")
			requireError(t, err, "commit SHA is not available")
			if posts.Load() != 0 {
				t.Fatal("sent a POST for a missing commit")
			}
			for i := 0; i < 2; i++ {
				out, err := service.Call(ctx, c.Name, createTag, args(tag, sha), "")
				if err != nil || !strings.Contains(string(out), sha) || !strings.Contains(string(out), tag) {
					t.Fatalf("create_tag: %q, %v", out, err)
				}
			}
			_, err = service.Call(ctx, c.Name, createTag, args(tag, otherSHA), "")
			requireError(t, err, "requested SHA")
			wantReads := int32(4)
			if preset.name == "gitlab" {
				wantReads++
			}
			if got := reads.Load(); got != wantReads || posts.Load() != 1 || commitChecks.Load() != 2 {
				t.Fatalf("tag calls: got %d tag GET, %d commit GET, %d POST, want %d tag GET, 2 commit GET, 1 POST",
					got, commitChecks.Load(), posts.Load(), wantReads)
			}
		})
	}
}
