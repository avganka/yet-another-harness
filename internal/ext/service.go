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
	Git                           core.GitRunner
	Store                         core.StateStore
	workspaceStateDirs            []string
}

type preparedCall struct {
	connector Connector
	id        identity
	secrets   map[string]string
	trusted   *trustedRun
}

func Open(ctx context.Context, root, home string) (*Service, error) {
	return OpenWithGit(ctx, core.NewExecGitRunner(), root, home)
}

func OpenWithGit(ctx context.Context, git core.GitRunner, root, home string) (*Service, error) {
	if git == nil {
		git = core.NewExecGitRunner()
	}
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
		Home: home, Connectors: connectors, Git: git, Store: core.NewFileStateStore(git),
		workspaceStateDirs: workspaceStateDirs,
	}, nil
}

func (s *Service) git() core.GitRunner {
	if s != nil && s.Git != nil {
		return s.Git
	}
	return core.NewExecGitRunner()
}

func (s *Service) stateStore() core.StateStore {
	if s != nil && s.Store != nil {
		return s.Store
	}
	return core.NewFileStateStore(s.git())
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

func (s *Service) prepare(name, action string) (preparedCall, error) {
	c, ok := s.Connectors[name]
	if !ok {
		return preparedCall{}, fmt.Errorf("unknown connector %q", name)
	}
	if action != "" && !c.allows(action) {
		return preparedCall{}, errors.New("FORBIDDEN: action denied by connector policy")
	}
	trusted, err := s.checkTrust(c)
	if err != nil {
		return preparedCall{}, err
	}
	id, err := s.identity(c)
	if err != nil {
		return preparedCall{}, err
	}
	if action != "" && c.writes(action) && id.Role == "reviewer" {
		return preparedCall{}, errors.New("FORBIDDEN: write actions are unavailable during review")
	}
	secrets, err := c.credentials(s.Home)
	if err != nil {
		return preparedCall{}, err
	}
	return preparedCall{connector: c, id: id, secrets: secrets, trusted: trusted}, nil
}

func (s *Service) prepareDoctor(name string) (preparedCall, error) {
	c, ok := s.Connectors[name]
	if !ok {
		return preparedCall{}, fmt.Errorf("unknown connector %q", name)
	}
	trusted, err := s.checkTrust(c)
	if err != nil {
		return preparedCall{}, err
	}
	id, err := s.doctorIdentity(c)
	if err != nil {
		return preparedCall{}, err
	}
	if !c.grantsRead() {
		return preparedCall{}, errors.New("FORBIDDEN: doctor requires permissions.read")
	}
	secrets, err := c.credentials(s.Home)
	if err != nil {
		return preparedCall{}, err
	}
	return preparedCall{connector: c, id: id, secrets: secrets, trusted: trusted}, nil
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
	prep, err := s.prepare(name, action)
	if err != nil {
		return nil, err
	}
	c, id, secrets, trusted := prep.connector, prep.id, prep.secrets, prep.trusted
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
	if rep := secretReplacer(redactions(c, secrets)); rep != nil {
		var output boundedBuffer
		if _, err := rep.WriteString(&output, masked); err != nil {
			return nil, err
		}
		masked = output.buffer.String()
	}
	masked = core.RedactWithSecrets(masked, nil)
	result, err := s.publish(c, action, requested, dir, masked)
	if err != nil {
		return nil, errors.New(redact(err.Error(), redactions(c, secrets)))
	}
	return result, nil
}

func (s *Service) Actions(ctx context.Context, name string) ([]Tool, error) {
	prep, err := s.prepare(name, "")
	if err != nil {
		return nil, err
	}
	c, id, secrets, trusted := prep.connector, prep.id, prep.secrets, prep.trusted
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
	rep := secretReplacer(redactions(c, secrets))
	var visible []Tool
	for _, tool := range tools {
		if !c.allows(tool.Name) || redactWithReplacer(tool.Name, rep) != tool.Name {
			continue
		}
		tool.Description = redactWithReplacer(tool.Description, rep)
		if len(tool.InputSchema) == 0 {
			tool.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		// Redact recursively to preserve JSON even when a value matches structural syntax.
		tool.InputSchema, err = redactSchemaWithReplacer(tool.InputSchema, rep)
		if err != nil {
			return nil, err
		}
		visible = append(visible, tool)
	}
	slices.SortFunc(visible, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	return visible, nil
}

func redactSchema(data json.RawMessage, secrets map[string]string) (json.RawMessage, error) {
	return redactSchemaWithReplacer(data, secretReplacer(secrets))
}

func redactSchemaWithReplacer(data json.RawMessage, rep *strings.Replacer) (json.RawMessage, error) {
	var schema any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if !json.Valid(data) || decoder.Decode(&schema) != nil {
		return nil, errors.New("invalid tool schema")
	}
	return json.Marshal(redactJSON(schema, rep))
}

func redactJSON(v any, rep *strings.Replacer) any {
	switch v := v.(type) {
	case string:
		return redactWithReplacer(v, rep)
	case []any:
		for i := range v {
			v[i] = redactJSON(v[i], rep)
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, child := range v {
			out[redactWithReplacer(key, rep)] = redactJSON(child, rep)
		}
		return out
	case json.Number:
		if redactWithReplacer(v.String(), rep) != v.String() {
			return "[REDACTED]"
		}
	}
	return v
}

func (s *Service) Doctor(ctx context.Context, name string) error {
	prep, err := s.prepareDoctor(name)
	if err != nil {
		return err
	}
	c, id, secrets, trusted := prep.connector, prep.id, prep.secrets, prep.trusted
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
