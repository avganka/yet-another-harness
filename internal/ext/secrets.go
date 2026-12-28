package ext

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

const minSecretRedactLen = 4

type secretPolicyRule struct {
	Hosts      []string `json:"hosts,omitempty"`
	Connectors []string `json:"connectors,omitempty"`
}

func readPrivate(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		f.Close()
		return nil, errors.New("private store must be a regular file with permissions 0600 or stricter")
	}
	return f, nil
}

func readSecretsWithLines(home string) (map[string]string, []string, error) {
	secrets := make(map[string]string)
	var lines []string
	f, err := readPrivate(filepath.Join(home, "env.local"))
	if os.IsNotExist(err) {
		return secrets, lines, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for line := 1; scanner.Scan(); line++ {
		rawLine := scanner.Text()
		lines = append(lines, rawLine)
		text := strings.TrimSpace(rawLine)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		key, raw, ok := strings.Cut(text, "=")
		var value string
		if !ok || !keyPattern.MatchString(key) || !strings.HasPrefix(raw, "\"") ||
			json.Unmarshal([]byte(raw), &value) != nil || strings.ContainsRune(value, 0) {
			return nil, nil, fmt.Errorf("env.local: invalid entry at line %d", line)
		}
		secrets[key] = value
	}
	if scanner.Err() != nil {
		return nil, nil, errors.New("env.local: failed to read entries")
	}
	return secrets, lines, nil
}

func readSecrets(home string) (map[string]string, error) {
	secrets, _, err := readSecretsWithLines(home)
	return secrets, err
}

func readSecretPolicy(home string) (map[string]secretPolicyRule, error) {
	policy := make(map[string]secretPolicyRule)
	f, err := readPrivate(filepath.Join(home, "secrets-policy.json"))
	if os.IsNotExist(err) {
		return policy, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := readLimited(f)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&policy); err != nil {
		return nil, fmt.Errorf("invalid secrets-policy.json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("invalid secrets-policy.json")
	}
	if policy == nil {
		return nil, errors.New("invalid secrets-policy.json")
	}
	return policy, nil
}

func SecretNames(home string) ([]string, error) {
	secrets, err := readSecrets(home)
	return slices.Sorted(maps.Keys(secrets)), err
}

// UpdateSecret sets or unsets a key under a lock shared by CLI processes,
// preserving existing comments, blank lines, and ordering in env.local.
func UpdateSecret(home, key string, value *string) error {
	if !keyPattern.MatchString(key) {
		return errors.New("invalid secret key")
	}
	if value != nil && (*value == "" || len(*value) > 8192 || strings.ContainsRune(*value, 0)) {
		return errors.New("invalid secret value")
	}
	return withStoreLock(home, "secrets", func() error {
		_, lines, err := readSecretsWithLines(home)
		if err != nil {
			return err
		}
		var formatted string
		if value != nil {
			encoded, _ := json.Marshal(*value)
			formatted = fmt.Sprintf("%s=%s", key, encoded)
		}
		var out []string
		replaced := false
		for _, rawLine := range lines {
			trimmed := strings.TrimSpace(rawLine)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				out = append(out, rawLine)
				continue
			}
			lineKey, _, _ := strings.Cut(trimmed, "=")
			if lineKey == key {
				if value != nil && !replaced {
					out = append(out, formatted)
					replaced = true
				}
				continue
			}
			out = append(out, rawLine)
		}
		if value != nil && !replaced {
			out = append(out, formatted)
		}
		content := ""
		if len(out) > 0 {
			content = strings.Join(out, "\n") + "\n"
		}
		return core.WriteFileAtomic(filepath.Join(home, "env.local"), []byte(content), 0600)
	})
}

func withStoreLock(home, name string, work func() error) error {
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(home, name+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return work()
}

func (c Connector) credentials(home string) (map[string]string, error) {
	keys := c.secretKeys()
	selected := make(map[string]string)
	if len(keys) == 0 {
		return selected, nil
	}
	secrets, err := readSecrets(home)
	if err != nil {
		return nil, err
	}
	policy, err := readSecretPolicy(home)
	if err != nil {
		return nil, err
	}
	var host string
	if c.BaseURL != "" {
		if u, err := url.Parse(c.BaseURL); err == nil {
			host = u.Host
		}
	}
	for _, key := range keys {
		if secrets[key] == "" {
			return nil, fmt.Errorf("MISSING_SECRET: %s", key)
		}
		if rule, ok := policy[key]; ok {
			if len(rule.Connectors) > 0 && !slices.Contains(rule.Connectors, c.Name) {
				return nil, fmt.Errorf("FORBIDDEN: secret %q is not allowed for connector %q", key, c.Name)
			}
			if len(rule.Hosts) > 0 {
				if host == "" || !slices.ContainsFunc(rule.Hosts, func(h string) bool { return strings.EqualFold(h, host) }) {
					return nil, fmt.Errorf("FORBIDDEN: secret %q is not allowed for host %q", key, host)
				}
			}
		}
		selected[key] = secrets[key]
	}
	return selected, nil
}

func redact(text string, secrets map[string]string) string {
	return redactWithReplacer(text, secretReplacer(secrets))
}

func redactWithReplacer(text string, rep *strings.Replacer) string {
	if text == "" {
		return text
	}
	if rep != nil {
		text = rep.Replace(text)
	}
	return core.RedactWithSecrets(text, nil)
}

func secretReplacer(secrets map[string]string) *strings.Replacer {
	if len(secrets) == 0 {
		return nil
	}
	values := make(map[string]bool)
	for _, value := range secrets {
		if len(value) < minSecretRedactLen {
			continue
		}
		encoded, _ := json.Marshal(value)
		for _, s := range []string{value, string(encoded[1 : len(encoded)-1]), url.QueryEscape(value), url.PathEscape(value), base64.StdEncoding.EncodeToString([]byte(value))} {
			if len(s) >= minSecretRedactLen {
				values[s] = true
			}
		}
	}
	if len(values) == 0 {
		return nil
	}
	keys := slices.Collect(maps.Keys(values))
	slices.SortFunc(keys, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	pairs := make([]string, 0, len(keys)*2)
	for _, value := range keys {
		pairs = append(pairs, value, "[REDACTED]")
	}
	return strings.NewReplacer(pairs...)
}
