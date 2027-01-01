package core

import (
	"path"
	"strings"
	"unicode"
)

var (
	secretTemplateSuffixes = []string{".example", ".sample", ".template", ".dist"}

	secretExactNames = map[string]bool{
		".env":             true,
		"id_rsa":           true,
		"id_ed25519":       true,
		"id_ecdsa":         true,
		"id_dsa":           true,
		"credentials.json": true,
		".netrc":           true,
		".npmrc":           true,
		".pypirc":          true,
		".pgpass":          true,
		".vault-token":     true,
		".keystore":        true,
		".jks":             true,
		".kdbx":            true,
		".htpasswd":        true,
	}

	secretExtensions = map[string]bool{
		".pem":      true,
		".key":      true,
		".p12":      true,
		".pfx":      true,
		".keystore": true,
		".jks":      true,
		".kdbx":     true,
		".htpasswd": true,
	}

	codeOrDocExtensions = map[string]bool{
		".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
		".mjs": true, ".cjs": true, ".py": true, ".rs": true, ".java": true,
		".kt": true, ".kts": true, ".swift": true, ".rb": true, ".php": true,
		".c": true, ".h": true, ".cc": true, ".cpp": true, ".hpp": true,
		".cs": true, ".scala": true, ".ex": true, ".exs": true, ".lua": true,
		".sh": true, ".bash": true, ".zsh": true, ".ps1": true, ".sql": true,
		".html": true, ".css": true, ".scss": true, ".vue": true, ".svelte": true,
		".md": true, ".mdx": true, ".rst": true, ".adoc": true, ".proto": true,
		".graphql": true,
	}
)

// IsSecretPath reports whether relPath points to a likely secret file or credential
// while allowing template examples (.example, .sample, .template, .dist) and
// ordinary source/documentation files named after secrets (e.g. src/secrets.go).
func IsSecretPath(relPath string) bool {
	norm := normalizeSecretRelPath(relPath)
	if norm == "" {
		return false
	}

	segments := strings.Split(norm, "/")
	base := segments[len(segments)-1]
	if hasTemplateSuffix(base) {
		return false
	}

	hasSecretsDir := false
	for _, seg := range segments[:len(segments)-1] {
		if seg == ".secrets" {
			return true
		}
		if seg == "secrets" {
			hasSecretsDir = true
		}
	}

	if secretExactNames[base] || strings.HasPrefix(base, ".env.") {
		return true
	}

	ext := path.Ext(base)
	if secretExtensions[ext] {
		return true
	}

	if strings.HasPrefix(base, ".tfstate") || strings.HasSuffix(base, ".tfstate") || strings.Contains(base, ".tfstate.") {
		return true
	}

	if len(segments) >= 2 {
		parent := segments[len(segments)-2]
		if parent == ".kube" && strings.HasPrefix(base, "config") {
			return true
		}
		if parent == ".docker" && base == "config.json" {
			return true
		}
		if parent == ".aws" && base == "credentials" {
			return true
		}
	}

	if codeOrDocExtensions[ext] {
		return false
	}

	if hasSecretsDir {
		return true
	}

	if strings.HasPrefix(base, "kubeconfig") || strings.HasPrefix(base, ".kubeconfig") {
		return true
	}

	return hasSecretToken(base)
}

func normalizeSecretRelPath(relPath string) string {
	p := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	for strings.HasPrefix(p, "./") || strings.HasPrefix(p, "/") {
		p = strings.TrimPrefix(p, "./")
		p = strings.TrimPrefix(p, "/")
	}
	p = path.Clean(p)
	p = strings.TrimPrefix(p, "/")
	if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return ""
	}
	return strings.ToLower(p)
}

func hasTemplateSuffix(base string) bool {
	for _, suf := range secretTemplateSuffixes {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	return false
}

func hasSecretToken(base string) bool {
	tokens := strings.FieldsFunc(base, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, tok := range tokens {
		if tok == "secret" || tok == "secrets" {
			return true
		}
	}
	return false
}
