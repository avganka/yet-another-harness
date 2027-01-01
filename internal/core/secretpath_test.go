package core

import "testing"

func TestIsSecretPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		// Empty / root
		{"", false},
		{".", false},
		{"/", false},

		// Existing .env and key/cert rules
		{".env", true},
		{".env.local", true},
		{".env.production", true},
		{"config/.env", true},
		{"./.env.local", true},
		{"/.env", true},
		{`config\.env.local`, true},
		{".ENV.LOCAL", true},
		{"id_rsa", true},
		{"ssh/id_ed25519", true},
		{"id_ecdsa", true},
		{"id_dsa", true},
		{"id_rsa.pub", false},
		{"ssh/id_ed25519.pub", false},
		{"cert.pem", true},
		{"server.KEY", true},
		{"bundle.p12", true},
		{"cert.pfx", true},
		{"credentials.json", true},
		{"auth/CREDENTIALS.JSON", true},

		// New #20 rules
		{"terraform.tfstate", true},
		{"infra/terraform.tfstate.backup", true},
		{".tfstate", true},
		{".tfstate.backup", true},
		{"kubeconfig", true},
		{"kubeconfig.yaml", true},
		{"deploy/kubeconfig-prod", true},
		{".kubeconfig", true},
		{"kubeconfig.go", false},
		{"docs/kubeconfig.md", false},
		{".kube/config", true},
		{".kube/config.yaml", true},
		{"home/.kube/config", true},
		{".docker/config.json", true},
		{"home/.docker/config.json", true},
		{"config.json", false},
		{".aws/credentials", true},
		{"home/.aws/credentials", true},
		{".netrc", true},
		{".npmrc", true},
		{"frontend/.npmrc", true},
		{".pypirc", true},
		{".pgpass", true},
		{".vault-token", true},
		{"release.keystore", true},
		{".keystore", true},
		{"truststore.jks", true},
		{".jks", true},
		{"vault.kdbx", true},
		{".kdbx", true},
		{"users.htpasswd", true},
		{".htpasswd", true},

		// Context-aware secrets directory: code/docs allowed in secrets/, strict in .secrets/
		{"secrets/main.go", false},
		{"internal/secrets/store.go", false},
		{"deploy/secrets/prod.yaml", true},
		{"deploy/secrets/db.go", false},
		{"docs/secrets/readme.md", false},
		{"secrets/.env", true},
		{"secrets/key.pem", true},
		{".secrets/main.go", true},
		{".secrets/db.json", true},
		{`deploy\secrets\app.ts`, false},

		// Context-aware secrets filename
		{"secrets.yaml", true},
		{"secrets.yml", true},
		{"secrets.json", true},
		{"secrets.toml", true},
		{"secrets.ini", true},
		{"secrets.env", true},
		{"secrets.cfg", true},
		{"secrets.conf", true},
		{"secrets.properties", true},
		{"secrets.xml", true},
		{"secrets.txt", true},
		{"secrets.tfvars", true},
		{"secrets.hcl", true},
		{"secrets", true},
		{".secrets", true},
		{"secrets.local", true},
		{"prod-secrets.yaml", true},
		{"app.secrets.json", true},
		{"my_secret.yaml", true},

		// Source code and documentation with "secrets" in name must NOT be blocked
		{"src/secrets.go", false},
		{"internal/plugins/secrets.go", false},
		{"internal/ext/secrets.go", false},
		{"src/secrets.ts", false},
		{"src/secrets.tsx", false},
		{"src/secrets.js", false},
		{"src/secrets.py", false},
		{"src/secrets.rs", false},
		{"docs/secrets.md", false},
		{"docs/secrets.mdx", false},
		{"scripts/secrets.sh", false},
		{"schema/secrets.proto", false},

		// Template suffixes must NOT be blocked
		{".env.example", false},
		{".env.local.sample", false},
		{".env.template", false},
		{".env.dist", false},
		{"secrets.yaml.example", false},
		{"kubeconfig.example", false},
		{".npmrc.example", false},
		{"credentials.json.example", false},
		{"secrets/db.yaml.sample", false},
	}

	for _, tc := range tests {
		if got := IsSecretPath(tc.path); got != tc.want {
			t.Errorf("IsSecretPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
