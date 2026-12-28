package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alexkalmuk/ai-harness/internal/core"
	"github.com/alexkalmuk/ai-harness/internal/ext"
)

func TestExtCLI(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	home := t.TempDir()
	t.Setenv("AGENT_FLOW_HOME", home)
	if output, err := exec.Command("git", "init", "-q").CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("external reply")) }))
	defer server.Close()
	dir := filepath.Join(".agent-flow", "connectors")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	project := `{"kind":"http","base_url":"` + server.URL + `","roles":["researcher"],"allow_actions":["get"],"actions":{"get":{"path":"/"}}}`
	if err := os.WriteFile(filepath.Join(dir, "source.json"), []byte(project), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, cmd := range [][]string{
		{"list", "--role", "researcher"}, {"actions", "source", "get"}, {"schema", "source", "get"}, {"doctor"},
		{"call", "source", "get", "--out", "response.txt"},
	} {
		if err := cmdExt(ctx, cmd); err != nil {
			t.Fatalf("%v: %v", cmd, err)
		}
	}
	if body, err := os.ReadFile("response.txt"); err != nil || string(body) != "external reply" {
		t.Fatal(string(body), err)
	}
	if err := os.WriteFile(filepath.Join(".git", "agent-flow-feature.json"), []byte(`{"stage":"reviewing"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := cmdExt(ctx, []string{"call", "source", "get"}); err == nil || !strings.Contains(err.Error(), "FORBIDDEN") {
		t.Fatal("review policy bypassed", err)
	}
	if err := cmdExt(ctx, []string{"call", "source", "get", "--role", "researcher"}); err == nil {
		t.Fatal("CLI accepted role override")
	}
	value := "local-secret-test"
	if err := ext.UpdateSecret(home, "CLI_KEY", &value); err != nil {
		t.Fatal(err)
	}
	if err := cmdSecrets(ctx, []string{"list"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdSecrets(ctx, []string{"unset", "CLI_KEY"}); err != nil {
		t.Fatal(err)
	}
	keys, err := ext.SecretNames(home)
	if err != nil || len(keys) != 0 {
		t.Fatal(keys, err)
	}
}

func TestExtCallArguments(t *testing.T) {
	for _, args := range [][]string{{"--out"}, {"{}", "{}"}, {"--role", "builder"}, {"--out", "a", "--out", "b"}} {
		if _, _, err := parseExtCall(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	body, path, err := parseExtCall([]string{"--out", "response.txt", `{"id":42}`})
	if err != nil || path != "response.txt" || !json.Valid(body) {
		t.Fatal(string(body), path, err)
	}
}

func TestExtCLIUsesConfiguredWorkspaceMountsForReviewPolicy(t *testing.T) {
	ctx := context.Background()
	git := core.NewExecGitRunner()
	workspaceRoot := t.TempDir()
	home := t.TempDir()
	t.Setenv("AGENT_FLOW_HOME", home)
	mountDir := filepath.Join(workspaceRoot, "services", "checkouts")
	mounted := filepath.Join(mountDir, "api")
	unregistered := filepath.Join(mountDir, "other")
	for _, repo := range []string{workspaceRoot, mounted, unregistered} {
		if err := os.MkdirAll(repo, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Run(ctx, repo, "init", "-q"); err != nil {
			t.Fatal(err)
		}
	}
	config := `{"repos_dir":"services/checkouts","repos":{"api":{"path":"services/checkouts/api"}}}`
	if err := os.WriteFile(filepath.Join(workspaceRoot, "workspace.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	stateStore := core.NewFileStateStore(git)
	statePath, err := stateStore.StatePath(ctx, workspaceRoot, "example")
	if err != nil {
		t.Fatal(err)
	}
	if err := stateStore.SaveAtomic(statePath, core.FlowState{Stage: "reviewing"}); err != nil {
		t.Fatal(err)
	}
	connectors := filepath.Join(home, "connectors")
	if err := os.Mkdir(connectors, 0700); err != nil {
		t.Fatal(err)
	}
	definition := `{"kind":"exec","command":["/bin/echo","ok"],"roles":["planner"],"allow_actions":["get"]}`
	if err := os.WriteFile(filepath.Join(connectors, "example.json"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("registered service", func(t *testing.T) {
		t.Chdir(mounted)
		err := cmdExt(ctx, []string{"call", "example", "get"})
		if err == nil || !strings.Contains(err.Error(), "unavailable in the current flow stage") {
			t.Fatalf("registered service must inherit workspace review policy, got %v", err)
		}
	})
	t.Run("independent repository", func(t *testing.T) {
		t.Chdir(unregistered)
		if err := cmdExt(ctx, []string{"call", "example", "get"}); err != nil {
			t.Fatalf("unregistered checkout should keep its own policy: %v", err)
		}
	})
}

func TestConfirmConnectorTrustCancelsOnContext(t *testing.T) {
	service := &ext.Service{
		Root:       t.TempDir(),
		Connectors: map[string]ext.Connector{"demo": {Name: "demo"}},
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- confirmConnectorTrustFrom(ctx, pr, io.Discard, service, map[string]string{"demo": "abc123"})
	}()
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
