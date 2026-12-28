package ext

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

type Service struct {
	Root, GitDir, CommonDir, Home string
	Connectors                    map[string]Connector
	workspaceStateDirs            []string
}

func Open(ctx context.Context, root, home string) (*Service, error) {
	git := core.NewExecGitRunner()
	gitDir, err := git.Run(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	commonDir, err := core.GitCommonDir(ctx, git, root)
	if err != nil {
		return nil, err
	}
	workspaceStateDirs, err := workspaceFlowGitDirs(ctx, git, root)
	if err != nil {
		return nil, err
	}
	connectors, err := Load(home, root)
	if err != nil {
		return nil, err
	}
	return &Service{
		Root: root, GitDir: core.ResolveClean(gitDir), CommonDir: core.ResolveClean(commonDir),
		Home: home, Connectors: connectors, workspaceStateDirs: workspaceStateDirs,
	}, nil
}

func Catalog(connectors map[string]Connector, role string) []Connector {
	var result []Connector
	for _, name := range slices.Sorted(maps.Keys(connectors)) {
		c := connectors[name]
		if role == "" || slices.Contains(c.Roles, role) {
			result = append(result, c)
		}
	}
	return result
}

func (s *Service) prepare(name, action string) (Connector, identity, map[string]string, *trustedRun, error) {
	c, ok := s.Connectors[name]
	if !ok {
		return c, identity{}, nil, nil, fmt.Errorf("unknown connector %q", name)
	}
	if action != "" && !c.allows(action) {
		return c, identity{}, nil, nil, errors.New("FORBIDDEN: action denied by connector policy")
	}
	trusted, err := s.checkTrust(c)
	if err != nil {
		return c, identity{}, nil, nil, err
	}
	id, err := s.identity(c)
	if err != nil {
		return c, id, nil, nil, err
	}
	if action != "" && c.writes(action) && id.Role == "reviewer" {
		return c, id, nil, nil, errors.New("FORBIDDEN: write actions are unavailable during review")
	}
	secrets, err := c.credentials(s.Home)
	return c, id, secrets, trusted, err
}

func redactions(c Connector, secrets map[string]string) map[string]string {
	if c.Auth == nil || c.Auth.Type != "basic" {
		return secrets
	}
	values := maps.Clone(secrets)
	pair := secrets[c.Auth.UsernameSecret] + ":" + secrets[c.Auth.Secret]
	values["basic credentials"] = base64.StdEncoding.EncodeToString([]byte(pair))
	return values
}

func (s *Service) Call(ctx context.Context, name, action string, args json.RawMessage, requested string) ([]byte, error) {
	if !validAction(action) {
		return nil, errors.New("invalid action name")
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(args, &object) != nil || object == nil {
		return nil, errors.New("args must be a JSON object")
	}
	c, id, secrets, trusted, err := s.prepare(name, action)
	if err != nil {
		return nil, err
	}
	var dir *os.Root
	if requested != "" {
		requested, err = outputPath(s.Root, requested)
		if err != nil {
			return nil, err
		}
		dir, err = outputParent(s.Root, filepath.Dir(requested), s.GitDir, s.CommonDir, s.Home)
		if err != nil {
			return nil, err
		}
		defer dir.Close()
		if _, err := dir.Lstat(filepath.Base(requested)); !os.IsNotExist(err) {
			return nil, errors.New("output path already exists or is inaccessible")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	in := Invocation{Action: action, Args: args, Role: id.Role, Slug: id.Slug, Root: s.Root}
	var data []byte
	switch c.Kind {
	case "exec":
		data, err = runCommand(ctx, s.Root, c.Command, secrets, trusted, in)
	case "http":
		switch {
		case c.Publication != "" && action == createTag:
			data, err = s.createTag(ctx, c, secrets, args)
		case c.Publication != "" && isForgeAction(action):
			data, err = s.callPublication(ctx, c, action, args)
		default:
			data, err = callHTTP(ctx, c, secrets, action, object)
		}
	case "mcp":
		data, err = s.callMCP(ctx, c, secrets, trusted, action, args)
	}
	if err != nil {
		return nil, errors.New(redact(err.Error(), redactions(c, secrets)))
	}
	masked := string(data)
	if len(secrets) > 0 {
		var output boundedBuffer
		if _, err := secretReplacer(redactions(c, secrets)).WriteString(&output, masked); err != nil {
			return nil, err
		}
		masked = output.buffer.String()
	}
	result, err := s.publish(c, action, requested, dir, masked)
	if err != nil {
		return nil, errors.New(redact(err.Error(), redactions(c, secrets)))
	}
	return result, nil
}

func (s *Service) Actions(ctx context.Context, name string) ([]Tool, error) {
	c, id, secrets, trusted, err := s.prepare(name, "")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	if !c.grantsRead() && (c.Kind == "mcp" || len(c.DescribeCommand) > 0) {
		return nil, errors.New("FORBIDDEN: action discovery requires permissions.read")
	}
	var tools []Tool
	switch {
	case c.Kind == "mcp":
		tools, err = s.mcpTools(ctx, c, secrets, trusted, true)
	case len(c.DescribeCommand) > 0:
		in := Invocation{Action: "describe", Args: json.RawMessage("{}"), Role: id.Role, Slug: id.Slug, Root: s.Root}
		var data []byte
		data, err = runCommand(ctx, s.Root, c.DescribeCommand, secrets, trusted, in)
		if err == nil && json.Unmarshal(data, &tools) != nil {
			err = errors.New("describe_command must return a JSON array of tools")
		}
	default:
		if c.Publication != "" {
			tools = append(tools, forgeTools...)
		}
		for _, action := range slices.Sorted(maps.Keys(c.Actions)) {
			def := c.Actions[action]
			schema := def.InputSchema
			if len(schema) == 0 && c.Kind == "http" {
				schema = httpSchema(def)
			}
			tools = append(tools, Tool{Name: action, Description: def.Description, InputSchema: schema})
		}
		if len(tools) == 0 && c.Kind == "exec" {
			for _, action := range c.AllowActions {
				if validAction(action) {
					tools = append(tools, Tool{Name: action})
				}
			}
		}
	}
	if err != nil {
		return nil, errors.New(redact(err.Error(), redactions(c, secrets)))
	}
	secrets = redactions(c, secrets)
	var visible []Tool
	for _, tool := range tools {
		if !c.allows(tool.Name) || redact(tool.Name, secrets) != tool.Name {
			continue
		}
		tool.Description = redact(tool.Description, secrets)
		if len(tool.InputSchema) == 0 {
			tool.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		// Redact recursively to preserve JSON even when a value matches structural syntax.
		tool.InputSchema, err = redactSchema(tool.InputSchema, secrets)
		if err != nil {
			return nil, err
		}
		visible = append(visible, tool)
	}
	slices.SortFunc(visible, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	return visible, nil
}

func redactSchema(data json.RawMessage, secrets map[string]string) (json.RawMessage, error) {
	var schema any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if !json.Valid(data) || decoder.Decode(&schema) != nil {
		return nil, errors.New("invalid tool schema")
	}
	return json.Marshal(redactJSON(schema, secrets))
}

func redactJSON(v any, secrets map[string]string) any {
	switch v := v.(type) {
	case string:
		return redact(v, secrets)
	case []any:
		for i := range v {
			v[i] = redactJSON(v[i], secrets)
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, child := range v {
			out[redact(key, secrets)] = redactJSON(child, secrets)
		}
		return out
	case json.Number:
		if redact(v.String(), secrets) != v.String() {
			return "[REDACTED]"
		}
	}
	return v
}

func (s *Service) Doctor(ctx context.Context, name string) error {
	c, id, secrets, trusted, err := s.prepare(name, "")
	if err != nil {
		return err
	}
	if !c.grantsRead() {
		return errors.New("FORBIDDEN: doctor requires permissions.read")
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	switch {
	case len(c.HealthCommand) > 0:
		_, err = runCommand(ctx, s.Root, c.HealthCommand, secrets, trusted, Invocation{Action: "health", Args: json.RawMessage("{}"), Role: id.Role, Slug: id.Slug, Root: s.Root})
	case c.Kind == "exec":
		if trusted != nil {
			err = trusted.verify()
		} else {
			_, err = resolveCommand(s.Root, c.Command[0])
		}
	case c.Kind == "http":
		err = checkHTTP(ctx, c, secrets)
	case c.Kind == "mcp":
		_, err = s.mcpTools(ctx, c, secrets, trusted, false)
	}
	if err != nil {
		return errors.New(redact(err.Error(), redactions(c, secrets)))
	}
	return nil
}
