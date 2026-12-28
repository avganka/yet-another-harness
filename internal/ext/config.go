package ext

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

const maxResponse = 64 << 20

var (
	validRoles    = []string{"researcher", "planner", "builder", "reviewer"}
	namePattern   = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)
	keyPattern    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	headerPattern = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_|~-]+$`)
)

// ValidRole reports whether role is one of the built-in agent-flow workflow roles.
func ValidRole(role string) bool {
	return slices.Contains(validRoles, role)
}

type Connector struct {
	core.ConnectorConfig
	Name    string
	Project bool
}

func Home() (string, error) {
	if value := os.Getenv("AGENT_FLOW_HOME"); value != "" {
		return filepath.Abs(value)
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".agent-flow"), err
}

const projectConnectorsDir = ".agent-flow/connectors"

// Load merges personal and project connector files. Project entries replace
// personal entries with the same name, including their permissions and credentials.
func Load(home, root string) (map[string]Connector, error) {
	out := make(map[string]Connector)
	for _, scope := range []struct {
		path    string
		project bool
	}{
		{filepath.Join(home, "connectors"), false},
		{filepath.Join(root, projectConnectorsDir), true},
	} {
		if scope.project && root == "" {
			continue
		}
		configs, err := loadConnectorFiles(scope.path)
		if err != nil {
			return nil, err
		}
		for name, cfg := range configs {
			out[name] = Connector{ConnectorConfig: cfg, Name: name, Project: scope.project}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(out)) {
		if err := out[name].validate(); err != nil {
			return nil, fmt.Errorf("connector %q: %w", name, err)
		}
	}
	return out, nil
}

func loadConnectorFiles(dir string) (map[string]core.ConnectorConfig, error) {
	configs := make(map[string]core.ConnectorConfig)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return configs, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || entry.IsDir() {
			continue
		}
		file := filepath.Join(dir, entry.Name())
		if !entry.Type().IsRegular() {
			return nil, fmt.Errorf("%s: expected a regular connector file", file)
		}
		if !validAction(name) {
			return nil, fmt.Errorf("%s: invalid connector name", file)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var cfg *core.ConnectorConfig
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return nil, fmt.Errorf("%s: invalid connector object: %w", file, err)
		}
		var trailing any
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: expected one connector object with a kind", file)
		}
		if cfg == nil || cfg.Kind == "" {
			return nil, fmt.Errorf("%s: expected one connector object with a kind", file)
		}
		configs[name] = *cfg
	}
	return configs, nil
}

func (c Connector) validate() error {
	if err := c.validateMetadata(); err != nil {
		return err
	}
	if err := c.validateDriver(); err != nil {
		return err
	}
	if err := c.validateURLAndAuth(); err != nil {
		return err
	}
	return c.validateActions()
}

func (c Connector) validateMetadata() error {
	if !namePattern.MatchString(c.Name) {
		return errors.New("invalid name")
	}
	if strings.ContainsAny(c.Description+c.Skill, "\r\n\x00") {
		return errors.New("description and skill must fit on one line")
	}
	if c.Skill != "" && (!filepath.IsLocal(c.Skill) || hasParent(c.Skill)) {
		return errors.New("skill must be a relative path")
	}
	if c.TimeoutSeconds < 0 || c.TimeoutSeconds > 3600 || c.MaxOutputBytes < 0 || c.MaxOutputBytes > maxResponse {
		return errors.New("invalid timeout_seconds or max_output_bytes")
	}
	for _, role := range c.Roles {
		if !ValidRole(role) {
			return errors.New("invalid role")
		}
	}
	for _, pattern := range slices.Concat(c.AllowActions, c.DenyActions, c.WriteActions) {
		if _, err := path.Match(pattern, ""); err != nil || pattern == "" {
			return errors.New("invalid action glob")
		}
	}
	for _, key := range c.secretKeys() {
		if !keyPattern.MatchString(key) || key == "PATH" || key == "HOME" || key == "BASH_ENV" || key == "ENV" || strings.HasPrefix(key, "LD_") || strings.HasPrefix(key, "DYLD_") {
			return errors.New("invalid or reserved secret key")
		}
	}
	for _, command := range c.commands() {
		if command[0] == "" || slices.ContainsFunc(command, func(s string) bool { return strings.ContainsRune(s, 0) }) {
			return errors.New("invalid command")
		}
	}
	return nil
}

func (c Connector) validateDriver() error {
	switch c.Kind {
	case "exec":
		if len(c.Command) == 0 || c.Auth != nil {
			return errors.New("exec requires command and uses env secrets")
		}
	case "http":
		if c.BaseURL == "" {
			return errors.New("http requires base_url")
		}
	case "mcp":
		switch c.Transport {
		case "stdio", "":
			if len(c.Command) == 0 || c.Auth != nil {
				return errors.New("stdio MCP requires command and uses env secrets")
			}
		case "http", "sse":
			if c.BaseURL == "" {
				return errors.New("HTTP MCP requires base_url")
			}
		default:
			return errors.New("invalid MCP transport")
		}
	default:
		return errors.New("invalid kind")
	}
	if c.Publication != "" {
		if c.Kind != "http" || c.Auth == nil || (c.Publication != "github" && c.Publication != "gitlab") {
			return errors.New("publication requires an authenticated HTTP connector and github or gitlab")
		}
	}
	if c.HealthPath != "" {
		if c.Kind != "http" || len(c.HealthCommand) != 0 || strings.ContainsAny(c.HealthPath, "{}") {
			return errors.New("health_path requires HTTP, a static path and no health_command")
		}
		if err := validateHTTPPath(c.HealthPath); err != nil {
			return fmt.Errorf("invalid health_path: %w", err)
		}
	}
	return nil
}

func (c Connector) validateURLAndAuth() error {
	if c.BaseURL != "" {
		u, err := url.Parse(c.BaseURL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Fragment != "" {
			return errors.New("base_url must be an HTTP(S) URL without userinfo or fragment")
		}
		if c.Kind == "http" && u.RawQuery != "" {
			return errors.New("HTTP base_url cannot contain a query")
		}
		if len(c.AllowedHosts) != 0 && !slices.ContainsFunc(c.AllowedHosts, func(s string) bool { return strings.EqualFold(s, u.Host) }) {
			return errors.New("base_url host is outside allowed_hosts")
		}
		if c.Auth != nil && u.Scheme != "https" && !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname()) {
			return errors.New("credentials require HTTPS or a loopback URL")
		}
	}
	if a := c.Auth; a != nil {
		if a.Secret == "" || (a.Type == "basic" && a.UsernameSecret == "") ||
			(a.Type == "header" && (!headerPattern.MatchString(a.Header) || strings.EqualFold(a.Header, "Host") || strings.EqualFold(a.Header, "Proxy-Authorization"))) ||
			!slices.Contains([]string{"bearer", "basic", "header"}, a.Type) {
			return errors.New("invalid auth configuration")
		}
	}
	return nil
}

func (c Connector) validateActions() error {
	for name, action := range c.Actions {
		if c.Publication != "" && isForgeAction(name) {
			return errors.New("built-in forge action names are declared by allow_actions")
		}
		if !validAction(name) {
			return errors.New("invalid action name")
		}
		if len(action.InputSchema) > 0 {
			var schema map[string]any
			if json.Unmarshal(action.InputSchema, &schema) != nil || schema == nil {
				return errors.New("input_schema must be an object")
			}
		}
		if c.Kind == "http" {
			switch action.Method {
			case "", http.MethodGet, http.MethodHead:
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				if !c.grantsWrite() {
					return fmt.Errorf("HTTP action %q requires permissions.write", name)
				}
			default:
				return fmt.Errorf("unsupported HTTP method in action %q", name)
			}
			if err := validateHTTPPath(action.Path); err != nil {
				return fmt.Errorf("invalid HTTP action path: %w", err)
			}
		}
	}
	return nil
}

func validAction(name string) bool { return namePattern.MatchString(name) }

func (c Connector) commands() [][]string {
	var commands [][]string
	for _, cmd := range [][]string{c.Command, c.DescribeCommand, c.HealthCommand} {
		if len(cmd) > 0 {
			commands = append(commands, cmd)
		}
	}
	return commands
}

func (c Connector) secretKeys() []string {
	keys := slices.Clone(c.Secrets)
	if c.Auth != nil {
		keys = append(keys, c.Auth.Secret)
		if c.Auth.UsernameSecret != "" {
			keys = append(keys, c.Auth.UsernameSecret)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (c Connector) timeout() time.Duration {
	if c.TimeoutSeconds == 0 {
		return 30 * time.Second
	}
	return time.Duration(c.TimeoutSeconds) * time.Second
}

func (c Connector) outputLimit() int {
	if c.MaxOutputBytes == 0 {
		return 12288
	}
	return c.MaxOutputBytes
}

func hasParent(p string) bool { return slices.Contains(strings.Split(filepath.ToSlash(p), "/"), "..") }

// Compact formats connector metadata for one-line displays.
func Compact(s string, limit int) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)), " ")
	runes := []rune(s)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return s
}
