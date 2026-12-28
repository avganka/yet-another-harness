package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/alexkalmuk/ai-harness/internal/ext"
)

const extUsage = `agent-flow ext list [--role <role>]
agent-flow ext actions <name> [query]
agent-flow ext schema <name> <action>
agent-flow ext call <name> <action> ['<json>'] [--out <path>]
agent-flow ext doctor
agent-flow ext trust [name]`

func cmdExt(ctx context.Context, args []string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Println(extUsage)
		return nil
	}
	root, err := gitTopLevel(ctx)
	if err != nil {
		return err
	}
	home, err := ext.Home()
	if err != nil {
		return err
	}
	service, err := ext.Open(ctx, root, home)
	if err != nil {
		return err
	}
	verb := args[0]
	args = args[1:]
	switch verb {
	case "list":
		role := ""
		if len(args) == 2 && args[0] == "--role" && slices.Contains([]string{"researcher", "planner", "builder", "reviewer"}, args[1]) {
			role = args[1]
		} else if len(args) != 0 {
			return errors.New(extUsage)
		}
		for _, c := range ext.Catalog(service.Connectors, role) {
			fmt.Printf("%s\t%s", c.Name, ext.Compact(c.Description, 160))
			if c.Skill != "" {
				fmt.Printf("\t%s", ext.Compact(c.Skill, 256))
			}
			fmt.Println()
		}
	case "actions", "schema":
		if len(args) == 0 || len(args) > 2 || (verb == "schema" && len(args) != 2) {
			return errors.New(extUsage)
		}
		tools, err := service.Actions(ctx, args[0])
		if err != nil {
			return err
		}
		query := ""
		if len(args) == 2 {
			query = args[1]
		}
		for _, tool := range tools {
			if verb == "schema" {
				if query != tool.Name {
					continue
				}
				encoder := json.NewEncoder(os.Stdout)
				encoder.SetIndent("", "  ")
				return encoder.Encode(tool.InputSchema)
			}
			if query != "" && !strings.Contains(strings.ToLower(tool.Name+" "+tool.Description), strings.ToLower(query)) {
				continue
			}
			fmt.Printf("%s\t%s\n", signature(tool), ext.Compact(tool.Description, 120))
		}
		if verb == "schema" {
			return errors.New("unknown or forbidden action")
		}
	case "call":
		if len(args) < 2 {
			return errors.New(extUsage)
		}
		input, out, err := parseExtCall(args[2:])
		if err != nil {
			return err
		}
		result, err := service.Call(ctx, args[0], args[1], input, out)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(result)
		return err
	case "doctor":
		if len(args) != 0 {
			return errors.New(extUsage)
		}
		var failed bool
		for _, c := range ext.Catalog(service.Connectors, "") {
			if err := service.Doctor(ctx, c.Name); err != nil {
				fmt.Printf("%s\t%s\n", c.Name, ext.Compact(err.Error(), 200))
				failed = true
			} else {
				fmt.Printf("%s\tOK\n", c.Name)
			}
		}
		if failed {
			return errors.New("external connector checks failed")
		}
	case "trust":
		if len(args) > 1 {
			return errors.New(extUsage)
		}
		if len(args) == 0 {
			for _, c := range ext.Catalog(service.Connectors, "") {
				if c.NeedsTrust() {
					args = append(args, c.Name)
				}
			}
		}
		return service.Trust(args, func(digests map[string]string) error {
			return confirmConnectorTrust(ctx, service, digests)
		})
	default:
		return errors.New(extUsage)
	}
	return nil
}

func parseExtCall(args []string) (json.RawMessage, string, error) {
	var input json.RawMessage
	var out string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--out":
			if out != "" || i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "--") {
				return nil, "", errors.New(extUsage)
			}
			i++
			out = args[i]
		case strings.HasPrefix(args[i], "-") || input != nil:
			return nil, "", errors.New(extUsage)
		default:
			input = json.RawMessage(args[i])
		}
	}
	if input == nil {
		input = json.RawMessage("{}")
	}
	return input, out, nil
}

func signature(tool ext.Tool) string {
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(tool.InputSchema, &schema)
	names := slices.Sorted(maps.Keys(schema.Properties))
	var params []string
	for i, name := range names {
		if i == 6 {
			params = append(params, "…")
			break
		}
		kind := schema.Properties[name].Type
		if kind == "" {
			kind = "any"
		}
		params = append(params, ext.Compact(name, 32)+": "+ext.Compact(kind, 18))
	}
	return tool.Name + "(" + strings.Join(params, ", ") + ")"
}

func confirmConnectorTrust(ctx context.Context, service *ext.Service, digests map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return errors.New("connector trust requires confirmation in an interactive terminal")
	}
	defer tty.Close()
	return confirmConnectorTrustFrom(ctx, tty, tty, service, digests)
}

func confirmConnectorTrustFrom(ctx context.Context, r io.Reader, w io.Writer, service *ext.Service, digests map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fmt.Fprintf(w, "Проект %q\n", service.Root)
	for _, name := range slices.Sorted(maps.Keys(digests)) {
		c := service.Connectors[name]
		fmt.Fprintf(w, "%s  SHA-256 %s\n", name, digests[name])
		for _, cmd := range [][]string{c.Command, c.DescribeCommand, c.HealthCommand} {
			if len(cmd) > 0 {
				fmt.Fprintf(w, "  argv %q\n", cmd)
			}
		}
		if c.BaseURL != "" {
			fmt.Fprintf(w, "  URL %q\n", c.BaseURL)
		}
		if c.Auth != nil {
			fmt.Fprintf(w, "  auth %q\n", c.Auth.Type)
		}
		if c.Permissions != nil {
			fmt.Fprintf(w, "  permissions read=%t write=%t\n", c.Permissions.Read, c.Permissions.Write)
		}
		if c.Publication != "" {
			fmt.Fprintf(w, "  publication %q\n", c.Publication)
		}
		if len(c.Secrets) > 0 {
			fmt.Fprintf(w, "  secrets %q\n", c.Secrets)
		}
		if len(c.TrustFiles) > 0 {
			fmt.Fprintf(w, "  trust_files %q\n", c.TrustFiles)
		}
	}
	fmt.Fprint(w, "Для подтверждения доверия введите trust: ")
	type result struct {
		answer string
		err    error
	}
	input := make(chan result, 1)
	go func() {
		answer, err := bufio.NewReader(r).ReadString('\n')
		input <- result{answer, err}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case res := <-input:
		if err := ctx.Err(); err != nil {
			return err
		}
		if res.err != nil || strings.TrimSpace(res.answer) != "trust" {
			return errors.New("connector trust was not confirmed")
		}
		return nil
	}
}

func cmdSecrets(ctx context.Context, args []string) error {
	const usage = "agent-flow secrets set <KEY> | unset <KEY> | list"
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Println(usage)
		return nil
	}
	home, err := ext.Home()
	if err != nil {
		return err
	}
	switch {
	case args[0] == "list" && len(args) == 1:
		names, err := ext.SecretNames(home)
		if err != nil {
			return err
		}
		for _, name := range names {
			fmt.Println(name)
		}
		return nil
	case args[0] == "unset" && len(args) == 2:
		return ext.UpdateSecret(home, args[1], nil)
	case args[0] == "set" && len(args) == 2:
		value, err := readSecret(ctx)
		if err != nil {
			return err
		}
		return ext.UpdateSecret(home, args[1], &value)
	default:
		return errors.New(usage)
	}
}

func readSecret(ctx context.Context) (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", errors.New("secret input requires an interactive terminal")
	}
	defer tty.Close()
	stty := "/bin/stty"
	if _, err := os.Stat(stty); err != nil {
		stty = filepath.Join("/usr/bin", "stty")
	}
	runStty := func(arg string) ([]byte, error) {
		cmd := exec.Command(stty, arg)
		cmd.Stdin = tty
		return cmd.Output()
	}
	state, err := runStty("-g")
	if err != nil {
		return "", errors.New("cannot read terminal settings")
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer stop()
	if _, err := runStty("-echo"); err != nil {
		return "", errors.New("cannot disable terminal echo")
	}
	defer func() { _, _ = runStty(strings.TrimSpace(string(state))); fmt.Fprintln(tty) }()
	fmt.Fprint(tty, "Значение секрета: ")
	type result struct {
		value string
		err   error
	}
	input := make(chan result, 1)
	go func() {
		value, err := bufio.NewReader(tty).ReadString('\n')
		input <- result{strings.TrimSuffix(strings.TrimSuffix(value, "\n"), "\r"), err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case result := <-input:
		return result.value, result.err
	}
}
