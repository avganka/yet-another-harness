package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectEnvSecretsFiltersNamesAndLengths(t *testing.T) {
	env := []string{
		"GIT_AUTHOR_NAME=AlexKalmukLongName",
		"SSH_AUTH_SOCK=/tmp/ssh-agent.sock",
		"SHORT_TOKEN=12345",
		"TEMPLATE_SECRET=${MY_VAR}",
		"MY_API_KEY=super_secret_value_123",
		"SERVICE_AUTH=bearer_raw_secret_456",
		"DB_PASSWORD=p@ssword_very_secret",
	}
	got := CollectEnvSecrets(env)
	joined := strings.Join(got, "|")
	for _, want := range []string{"super_secret_value_123", "bearer_raw_secret_456", "p@ssword_very_secret"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected secret %q in %v", want, got)
		}
	}
	for _, unwanted := range []string{"AlexKalmukLongName", "/tmp/ssh-agent.sock", "12345", "${MY_VAR}"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("must not treat %q as secret, got %v", unwanted, got)
		}
	}
}

func TestCollectDotEnvSecrets(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env.local")
	content := "# comment\nexport CUSTOM_TOKEN=\"my_dotenv_secret_999\"\nAPI_KEY=inline_secret_12345 # prod comment\nNORMAL_VAR=public_value_12345\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got := CollectDotEnvSecrets(envFile, filepath.Join(dir, ".env.missing"))
	if len(got) != 2 || got[0] != "my_dotenv_secret_999" || got[1] != "inline_secret_12345" {
		t.Fatalf("unexpected dotenv secrets: %v", got)
	}
}

func TestRedactPreservesJSONAndSHAs(t *testing.T) {
	sha := "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	payload := map[string]string{
		"commit":  sha,
		"custom":  "raw_secret_line1\nline2",
		"header":  "Authorization: Bearer top_secret_bearer_token",
		"url":     "https://alice:my_url_pass@git.example.com/repo.git",
		"github":  "ghp_1234567890abcdefghijklmnopqrstuvwxyz1234",
		"openai":  "sk-proj-abcdefghijklmnopqrstuvwxyz123456",
		"key":     "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----",
		"youtrack": "perm:YWxleA==.OTk=.secretpart",
	}
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}

	redacted := RedactWithSecrets(string(rawJSON), []string{"raw_secret_line1\nline2"})

	// Must remain valid JSON!
	var parsed map[string]string
	if err := json.Unmarshal([]byte(redacted), &parsed); err != nil {
		t.Fatalf("redacted output is not valid JSON: %v\n%s", err, redacted)
	}

	// Git SHA must NOT be redacted.
	if parsed["commit"] != sha {
		t.Fatalf("git SHA should stay intact, got %q", parsed["commit"])
	}
	if parsed["custom"] != "***" {
		t.Fatalf("custom env secret must be redacted, got %q", parsed["custom"])
	}
	if parsed["header"] != "Authorization: Bearer ***" {
		t.Fatalf("auth header mismatch: %q", parsed["header"])
	}
	if parsed["url"] != "https://alice:***@git.example.com/repo.git" {
		t.Fatalf("url creds mismatch: %q", parsed["url"])
	}
	for _, field := range []string{"github", "openai", "key", "youtrack"} {
		if parsed[field] != "***" {
			t.Fatalf("field %s must be redacted, got %q", field, parsed[field])
		}
	}

	// Truncated private key in plain text must not swallow following lines.
	plain := "line1\n-----BEGIN PRIVATE KEY----- truncated_part\nline3_must_survive\n"
	gotPlain := RedactWithSecrets(plain, nil)
	if !strings.Contains(gotPlain, "line3_must_survive") || strings.Contains(gotPlain, "truncated_part") {
		t.Fatalf("truncated private key in plain text mis-redacted: %q", gotPlain)
	}
}
