package ext

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestConnectorFilePrecedence(t *testing.T) {
	s := testService(t)
	personal := filepath.Join(s.Home, "connectors")
	project := filepath.Join(s.Root, projectConnectorsDir)
	for _, dir := range []string{personal, project, filepath.Join(personal, "nested")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	const fileConfig = `{"kind":"http","base_url":"https://example.test","roles":["researcher"]}`
	writeTestFile(t, filepath.Join(s.Home, "connectors.json"), `{"legacy":{"kind":"exec","command":["echo"]}}`, 0600)
	writeTestFile(t, filepath.Join(s.Root, ".agent-flow.json"), `{"connectors":{"inline":{"kind":"exec","command":["echo"]}}}`, 0600)
	writeTestFile(t, filepath.Join(personal, "personal.json"), fileConfig, 0600)
	writeTestFile(t, filepath.Join(personal, "shared.json"), `{"kind":"exec","command":["echo"],"secrets":["PERSONAL_TOKEN"]}`, 0600)
	writeTestFile(t, filepath.Join(personal, "nested", "ignored.json"), "{bad json", 0600)
	writeTestFile(t, filepath.Join(personal, "notes.txt"), "not a connector", 0600)
	writeTestFile(t, filepath.Join(project, "shared.json"), fileConfig, 0600)
	writeTestFile(t, filepath.Join(project, "project.json"), fileConfig, 0600)
	service, err := Open(context.Background(), s.Root, s.Home)
	if err != nil {
		t.Fatal(err)
	}
	connectors := service.Connectors
	if len(connectors) != 3 {
		t.Fatalf("unexpected connectors: %v", connectors)
	}
	for name, wantProject := range map[string]bool{
		"personal": false, "shared": true, "project": true,
	} {
		c := connectors[name]
		if c.Kind != "http" || c.Project != wantProject || len(c.Secrets) != 0 || len(c.Command) != 0 {
			t.Errorf("%s: wrong scope or inherited settings: %+v", name, c)
		}
	}
}

func TestProjectConnectorFileRequiresTrust(t *testing.T) {
	ctx := context.Background()
	s := testService(t)
	project := filepath.Join(s.Root, projectConnectorsDir)
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(project, "tool.json"), `{
	  "kind":"exec","command":["/bin/echo","approved"],"roles":["researcher"],"allow_actions":["get"]
	}`, 0600)
	service, err := Open(ctx, s.Root, s.Home)
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.Call(ctx, "tool", "get", emptyArgs, "")
	requireError(t, err, "needs fresh trust")
	trustTest(t, service, "tool")
	if _, err := service.Call(ctx, "tool", "get", emptyArgs, ""); err != nil {
		t.Fatal(err)
	}
	_, err = service.Call(ctx, "tool", "get", emptyArgs, ".agent-flow/connectors/new.json")
	requireError(t, err, "cannot target Git or harness configuration")
}

func TestInvalidConnectorFileNamesTheFile(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "connectors")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "bad.json"), `{"connectors":{}}`, 0600)
	_, err := Load(home, "")
	requireError(t, err, "bad.json")
}
