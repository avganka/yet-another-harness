package finish_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yah/internal/core"
	"yah/internal/finish"
)

func TestPlanWithOptionsDraftAndDisableAutoMerge(t *testing.T) {
	ctx := context.Background()
	main, _, _, end, state, harness := setupAcceptedFeature(t)

	// 1. DraftOnly outside finish_mode=pr fails.
	if _, err := finish.PlanWithOptions(ctx, harness, "demo", state, finish.PlanOptions{DraftOnly: true}); err == nil {
		t.Fatal("expected error when DraftOnly=true with finish_mode=local-merge")
	}

	// Set up PR mode with AutoMerge=true.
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
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	defaults, err := os.ReadFile(filepath.Join("..", "..", "examples", "connectors", "github.json"))
	if err != nil {
		t.Fatal(err)
	}
	var conn core.ConnectorConfig
	if err := json.Unmarshal(defaults, &conn); err != nil {
		t.Fatal(err)
	}
	conn.BaseURL = server.URL + "/api/v3"
	conn.AllowedHosts = []string{server.Listener.Addr().String()}
	conn.Permissions.Write = true
	connDir := filepath.Join(home, "connectors")
	if err := os.MkdirAll(connDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(conn)
	if err := os.WriteFile(filepath.Join(connDir, "github.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_TOKEN", "tok")

	harness.Git = publicationRemote{GitRunner: git, url: server.URL + "/team/app.git"}
	harness.Config.Git = &core.GitConfig{
		DefaultBranch: "main",
		FinishMode:    "pr",
		PushPolicy:    "feature-only",
		PR: &core.PRConfig{
			Connector: "github",
			Provider:  "github",
			Draft:     false,
			AutoMerge: true,
		},
	}
	state.End = end
	state.Approved = end

	// Normal plan has Draft=false, AutoMerge=true.
	normalPlan, err := finish.PlanWithOptions(ctx, harness, "demo", state, finish.PlanOptions{})
	if err != nil {
		t.Fatalf("normal PlanWithOptions failed: %v", err)
	}
	normalFP, err := finish.Fingerprint(normalPlan)
	if err != nil {
		t.Fatal(err)
	}

	// DraftOnly plan forces Draft=true, AutoMerge=false and produces a distinct fingerprint.
	draftPlan, err := finish.PlanWithOptions(ctx, harness, "demo", state, finish.PlanOptions{DraftOnly: true})
	if err != nil {
		t.Fatalf("draft PlanWithOptions failed: %v", err)
	}
	draftFP, err := finish.Fingerprint(draftPlan)
	if err != nil {
		t.Fatal(err)
	}
	if draftFP == normalFP {
		t.Fatal("expected distinct fingerprint for DraftOnly plan")
	}
	rawPubs, _ := json.Marshal(draftPlan["publish"])
	if !strings.Contains(string(rawPubs), `"draft":true`) || strings.Contains(string(rawPubs), `"auto_merge":true`) {
		t.Fatalf("expected draft=true and auto_merge=false in publish: %s", string(rawPubs))
	}

	// DisableAutoMerge alone keeps Draft=false and clears AutoMerge.
	noAutoPlan, err := finish.PlanWithOptions(ctx, harness, "demo", state, finish.PlanOptions{DisableAutoMerge: true})
	if err != nil {
		t.Fatalf("DisableAutoMerge PlanWithOptions failed: %v", err)
	}
	rawNoAuto, _ := json.Marshal(noAutoPlan["publish"])
	if strings.Contains(string(rawNoAuto), `"auto_merge":true`) || strings.Contains(string(rawNoAuto), `"draft":true`) {
		t.Fatalf("expected draft=false and auto_merge=false in publish: %s", string(rawNoAuto))
	}
}
