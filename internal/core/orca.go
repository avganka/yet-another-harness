package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// OrcaClient abstracts invoking the local Orca CLI in JSON mode.
type OrcaClient interface {
	Executable() (string, error)
	JSON(ctx context.Context, workspace string, args ...string) (map[string]any, error)
}

// ExecOrcaClient invokes the real local orca binary.
type ExecOrcaClient struct{}

// NewExecOrcaClient returns an OrcaClient backed by the local orca CLI.
func NewExecOrcaClient() *ExecOrcaClient {
	return &ExecOrcaClient{}
}

func (c *ExecOrcaClient) Executable() (string, error) {
	var candidates []string
	if configured := strings.TrimSpace(os.Getenv("ORCA_CLI_COMMAND")); configured != "" {
		candidates = []string{configured}
	} else if runtime.GOOS == "linux" {
		candidates = []string{"orca-ide"}
	} else {
		candidates = []string{"orca", "/Applications/Orca.app/Contents/Resources/bin/orca"}
	}
	for _, candidate := range candidates {
		if resolved, err := exec.LookPath(candidate); err == nil {
			return resolved, nil
		}
	}
	return "", errors.New("CLI Orca не найден. Запусти команду из терминала Orca или укажи ORCA_CLI_COMMAND.")
}

func (c *ExecOrcaClient) JSON(ctx context.Context, workspace string, args ...string) (map[string]any, error) {
	exe, err := c.Executable()
	if err != nil {
		return nil, err
	}
	cmdArgs := make([]string, 0, len(args)+3)
	cmdArgs = append(cmdArgs, args...)
	if len(args) == 0 || args[0] != "account" {
		cmdArgs = append(cmdArgs, "--environment", "local")
	}
	cmdArgs = append(cmdArgs, "--json")

	cmd := exec.CommandContext(ctx, exe, cmdArgs...)
	cmd.Dir = workspace
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	runErr := cmd.Run()

	label := strings.Join(args[:min(2, len(args))], " ")
	var payload map[string]any
	if err := json.Unmarshal(stdoutBuf.Bytes(), &payload); err != nil {
		detail := strings.TrimSpace(stderrBuf.String())
		if detail == "" {
			detail = strings.TrimSpace(stdoutBuf.String())
		}
		if detail == "" {
			detail = "нет ответа"
		}
		return nil, fmt.Errorf("Orca %s: %s", label, detail)
	}
	if okVal, _ := payload["ok"].(bool); okVal && runErr == nil {
		if result, ok := payload["result"].(map[string]any); ok {
			return result, nil
		}
	}
	errObj, ok := payload["error"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("Orca %s: неожиданный ответ", label)
	}
	detail, _ := errObj["message"].(string)
	if detail == "" {
		detail = "неизвестная ошибка"
	}
	code, _ := errObj["code"].(string)
	if code == "" {
		code = "error"
	}
	if dataObj, ok := errObj["data"].(map[string]any); ok {
		if recRaw, ok := dataObj["recoveryCommand"].([]any); ok && len(recRaw) > 0 {
			parts := make([]string, 0, len(recRaw))
			allStrings := true
			for _, item := range recRaw {
				s, ok := item.(string)
				if !ok {
					allStrings = false
					break
				}
				parts = append(parts, ShellQuote(s))
			}
			if allStrings {
				detail = fmt.Sprintf("%s\nПовтори именно эту команду из %s:\n%s", detail, workspace, strings.Join(parts, " "))
			}
		}
	}
	return nil, fmt.Errorf("Orca %s (%s): %s", label, code, detail)
}

// ShellQuote quotes a single shell token safely for POSIX shells.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '_' || r == '-' || r == '.' || r == '/' || r == ':' || r == '@' || r == '+' || r == '=') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ShellJoin joins tokens into a POSIX-safe command string.
func ShellJoin(parts []string) string {
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = ShellQuote(p)
	}
	return strings.Join(quoted, " ")
}
