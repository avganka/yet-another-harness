package core

import (
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
)

var (
	// Matches secret-looking env var names; AUTH is matched as a standalone word to avoid GIT_AUTHOR_NAME.
	secretEnvNameRe = regexp.MustCompile(`(?i)TOKEN|SECRET|PASSW(?:ORD|D)?|API_?KEY|(?:^|_)AUTH(?:$|_)`)
	// Socket paths (e.g. SSH_AUTH_SOCK) are not secrets.
	notSecretEnvNameRe = regexp.MustCompile(`(?i)_SOCK$`)

	redactPrivateKeyFullRe = regexp.MustCompile(
		`(?s)-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----(?:[^"\\]|\\.)*?-----END [A-Z ]*PRIVATE KEY(?: BLOCK)?-----`,
	)
	redactPrivateKeyTruncRe = regexp.MustCompile(
		`-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----(?:[^\n"\\]|\\.)*`,
	)
	redactAuthHeaderRe = regexp.MustCompile(
		`(?i)(Authorization["']?\s*[:=]\s*["']?(?:Bearer|Basic|Token|ApiKey)\s+)[^\s"'\\]+`,
	)
	redactURLCredsRe = regexp.MustCompile(
		`(https?://[^/\s:@"'\\]+:)[^/\s@"'\\]+(@)`,
	)

	redactTokenPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}\b`),
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}\b`),
		regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`),
		regexp.MustCompile(`\bsk-(?:proj-|ant-api\d+-)?[A-Za-z0-9_-]{20,}\b`),
		regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`),
		regexp.MustCompile(`\bAIza[0-9A-Za-z\-_]{35}\b`),
		regexp.MustCompile(`\b(?:sk|rk)_live_[0-9a-zA-Z]{24,}\b`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`),
		regexp.MustCompile(`\bperm:[A-Za-z0-9_.~+/=-]{8,}`),
	}
)

// CollectEnvSecrets extracts values of secret-looking environment variables (KEY=VAL pairs).
func CollectEnvSecrets(environ []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, entry := range environ {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if !isSecretKey(k) || !isRedactableValue(v) {
			continue
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// CollectDotEnvSecrets reads KEY=VALUE pairs from local dotenv files (if present)
// and returns values of secret-looking keys. Missing/unreadable files are ignored.
func CollectDotEnvSecrets(paths ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			line = strings.TrimPrefix(line, "export ")
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
				v = v[1 : len(v)-1]
			} else if idx := strings.Index(v, " #"); idx >= 0 {
				v = strings.TrimSpace(v[:idx])
			} else if idx := strings.Index(v, "\t#"); idx >= 0 {
				v = strings.TrimSpace(v[:idx])
			}
			if !isSecretKey(k) || !isRedactableValue(v) {
				continue
			}
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out
}

func isSecretKey(k string) bool {
	return secretEnvNameRe.MatchString(k) && !notSecretEnvNameRe.MatchString(k)
}

func isRedactableValue(v string) bool {
	return len(v) >= 8 && !strings.HasPrefix(v, "${")
}

// Redact replaces known environment secrets and high-confidence secret formats with ***.
// Replacements never cross quotes or backslashes so JSON/JSONL documents remain valid.
func Redact(text string) string {
	return RedactWithSecrets(text, CollectEnvSecrets(os.Environ()))
}

// RedactWithSecrets masks the provided literal secret values (raw and JSON-escaped)
// plus structural patterns (private keys, Authorization headers, URL credentials, known tokens).
func RedactWithSecrets(text string, secrets []string) string {
	if text == "" {
		return text
	}
	// 1. Literal known secrets first (longest first so prefixes don't leave tails behind).
	unique := make([]string, 0, len(secrets))
	seen := map[string]bool{}
	for _, s := range secrets {
		if !isRedactableValue(s) || seen[s] {
			continue
		}
		seen[s] = true
		unique = append(unique, s)
	}
	sort.Slice(unique, func(i, j int) bool {
		if len(unique[i]) != len(unique[j]) {
			return len(unique[i]) > len(unique[j])
		}
		return unique[i] < unique[j]
	})
	for _, val := range unique {
		if encoded, err := json.Marshal(val); err == nil && len(encoded) >= 2 {
			escaped := string(encoded[1 : len(encoded)-1])
			if escaped != val {
				text = strings.ReplaceAll(text, escaped, "***")
			}
		}
		text = strings.ReplaceAll(text, val, "***")
	}

	// 2. Structural patterns (private keys, Authorization headers, URL passwords).
	text = redactPrivateKeyFullRe.ReplaceAllString(text, "***")
	text = redactPrivateKeyTruncRe.ReplaceAllString(text, "***")
	text = redactAuthHeaderRe.ReplaceAllString(text, "${1}***")
	text = redactURLCredsRe.ReplaceAllString(text, "${1}***${2}")

	// 3. High-confidence known token formats (no entropy heuristics so git SHAs stay intact).
	for _, rx := range redactTokenPatterns {
		text = rx.ReplaceAllString(text, "***")
	}
	return text
}
