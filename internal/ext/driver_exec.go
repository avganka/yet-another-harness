package ext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

type Invocation struct {
	Action string          `json:"action"`
	Args   json.RawMessage `json:"args"`
	Role   string          `json:"role"`
	Slug   string          `json:"slug"`
	Root   string          `json:"root"`
}

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type boundedBuffer struct{ buffer bytes.Buffer }

func (b *boundedBuffer) WriteString(p string) (int, error) {
	if len(p) > maxResponse-b.buffer.Len() {
		return 0, errors.New("connector output exceeds 64 MiB limit")
	}
	return b.buffer.WriteString(p)
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if len(p) > maxResponse-b.buffer.Len() {
		return 0, errors.New("connector output exceeds 64 MiB limit")
	}
	return b.buffer.Write(p)
}

func isolatedCommand(ctx context.Context, root string, argv []string, secrets map[string]string, trusted *trustedRun) (*exec.Cmd, error) {
	var filename string
	if trusted != nil {
		if err := trusted.verify(); err != nil {
			return nil, err
		}
		var ok bool
		filename, ok = trusted.executables[argv[0]]
		if !ok {
			return nil, errors.New("connector executable unavailable")
		}
	} else {
		var err error
		filename, err = resolveCommand(root, argv[0])
		if err != nil {
			return nil, errors.New("connector executable unavailable")
		}
	}
	cmd := exec.CommandContext(ctx, filename, argv[1:]...)
	cmd.Dir = root
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	for _, key := range slices.Sorted(maps.Keys(secrets)) {
		cmd.Env = append(cmd.Env, key+"="+secrets[key])
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	return cmd, nil
}

func classifyStandardError(outputs ...string) error {
	for _, code := range []string{"AUTH_EXPIRED", "MISSING_SECRET", "FORBIDDEN"} {
		for _, output := range outputs {
			first, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
			if first == code || strings.HasPrefix(first, code+":") {
				if code == "AUTH_EXPIRED" {
					return errors.New("AUTH_EXPIRED: ask the user to sign in again before retrying")
				}
				return errors.New(code)
			}
		}
	}
	return nil
}

func runCommand(ctx context.Context, root string, argv []string, secrets map[string]string, trusted *trustedRun, in Invocation) ([]byte, error) {
	cmd, err := isolatedCommand(ctx, root, argv, secrets, trusted)
	if err != nil {
		return nil, err
	}
	input, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	cmd.Stdin = bytes.NewReader(append(input, '\n'))
	var stdout boundedBuffer
	var stderr boundedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if stdErr := classifyStandardError(stdout.buffer.String(), stderr.buffer.String()); stdErr != nil {
			return nil, stdErr
		}
		return nil, fmt.Errorf("connector command failed: %w", err)
	}
	return stdout.buffer.Bytes(), nil
}

func readLimited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxResponse+1))
	if len(data) > maxResponse {
		return nil, errors.New("connector response exceeds 64 MiB limit")
	}
	return data, err
}
