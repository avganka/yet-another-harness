package ext

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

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

func readSecrets(home string) (map[string]string, error) {
	secrets := make(map[string]string)
	f, err := readPrivate(filepath.Join(home, "env.local"))
	if os.IsNotExist(err) {
		return secrets, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		key, raw, ok := strings.Cut(text, "=")
		var value string
		if !ok || !keyPattern.MatchString(key) || !strings.HasPrefix(raw, "\"") ||
			json.Unmarshal([]byte(raw), &value) != nil || strings.ContainsRune(value, 0) {
			return nil, fmt.Errorf("env.local: invalid entry at line %d", line)
		}
		secrets[key] = value
	}
	if scanner.Err() != nil {
		return nil, errors.New("env.local: failed to read entries")
	}
	return secrets, nil
}

func SecretNames(home string) ([]string, error) {
	secrets, err := readSecrets(home)
	return slices.Sorted(maps.Keys(secrets)), err
}

// UpdateSecret sets or unsets a key under a lock shared by CLI processes.
func UpdateSecret(home, key string, value *string) error {
	if !keyPattern.MatchString(key) {
		return errors.New("invalid secret key")
	}
	if value != nil && (*value == "" || len(*value) > 8192 || strings.ContainsRune(*value, 0)) {
		return errors.New("invalid secret value")
	}
	return withStoreLock(home, "secrets", func() error {
		secrets, err := readSecrets(home)
		if err != nil {
			return err
		}
		if value == nil {
			delete(secrets, key)
		} else {
			secrets[key] = *value
		}
		var output strings.Builder
		for _, name := range slices.Sorted(maps.Keys(secrets)) {
			encoded, _ := json.Marshal(secrets[name])
			fmt.Fprintf(&output, "%s=%s\n", name, encoded)
		}
		return core.WriteFileAtomic(filepath.Join(home, "env.local"), []byte(output.String()), 0600)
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
	for _, key := range keys {
		if secrets[key] == "" {
			return nil, fmt.Errorf("MISSING_SECRET: %s", key)
		}
		selected[key] = secrets[key]
	}
	return selected, nil
}

func redact(text string, secrets map[string]string) string {
	if len(secrets) == 0 {
		return text
	}
	return secretReplacer(secrets).Replace(text)
}

func secretReplacer(secrets map[string]string) *strings.Replacer {
	values := make(map[string]bool)
	for _, value := range secrets {
		encoded, _ := json.Marshal(value)
		for _, s := range []string{value, string(encoded[1 : len(encoded)-1]), url.QueryEscape(value), url.PathEscape(value), base64.StdEncoding.EncodeToString([]byte(value))} {
			if s != "" {
				values[s] = true
			}
		}
	}
	keys := slices.Collect(maps.Keys(values))
	slices.SortFunc(keys, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	var pairs []string
	for _, value := range keys {
		pairs = append(pairs, value, "[REDACTED]")
	}
	return strings.NewReplacer(pairs...)
}
