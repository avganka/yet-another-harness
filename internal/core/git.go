package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// GitRunner abstracts git command execution for dependency injection and testing.
type GitRunner interface {
	Run(ctx context.Context, dir string, args ...string) (string, error)
	RunRaw(ctx context.Context, dir string, args ...string) (string, error)
	Lines(ctx context.Context, dir string, args ...string) ([]string, error)
	RunWithEnv(ctx context.Context, dir string, env []string, stdin string, args ...string) (stdout, stderr string, exitCode int, err error)
}

// ExecGitRunner executes git subprocesses via os/exec.
type ExecGitRunner struct{}

// NewExecGitRunner returns a standard GitRunner backed by os/exec.
func NewExecGitRunner() *ExecGitRunner {
	return &ExecGitRunner{}
}

func (g *ExecGitRunner) Run(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := g.RunRaw(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (g *ExecGitRunner) RunRaw(ctx context.Context, dir string, args ...string) (string, error) {
	stdout, stderr, code, err := g.RunWithEnv(ctx, dir, nil, "", args...)
	if err != nil {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = strings.TrimSpace(stdout)
		}
		if detail == "" {
			return "", fmt.Errorf("git %s (exit %d): %w", strings.Join(args, " "), code, err)
		}
		return "", fmt.Errorf("git %s (exit %d): %s", strings.Join(args, " "), code, detail)
	}
	return stdout, nil
}

func (g *ExecGitRunner) Lines(ctx context.Context, dir string, args ...string) ([]string, error) {
	out, err := g.RunRaw(ctx, dir, args...)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

func (g *ExecGitRunner) RunWithEnv(ctx context.Context, dir string, env []string, stdin string, args ...string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return stdoutBuf.String(), stderrBuf.String(), exitCode, err
}

// StatusPaths returns changed/untracked paths from git status --porcelain -uall.
func StatusPaths(ctx context.Context, git GitRunner, dir string) ([]string, error) {
	out, err := git.RunRaw(ctx, dir, "status", "--porcelain", "-uall")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if len(line) < 4 {
			continue
		}
		raw := line[3:]
		if idx := strings.Index(raw, " -> "); idx >= 0 {
			raw = raw[idx+4:]
		}
		paths = append(paths, strings.Trim(raw, `"`))
	}
	return paths, nil
}

// GitCommonDir resolves the absolute git common directory for a repository/worktree.
func GitCommonDir(ctx context.Context, git GitRunner, dir string) (string, error) {
	common, err := git.Run(ctx, dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	resolved, err := filepath.EvalSymlinks(common)
	if err == nil {
		return resolved, nil
	}
	return filepath.Clean(common), nil
}

// BytesDigest returns the lowercase hex SHA-256 of data.
func BytesDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// FileDigest returns the SHA-256 digest of a regular file. If absent, exists is false and err is nil.
func FileDigest(path string) (digest string, exists bool, err error) {
	info, statErr := os.Stat(path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return "", false, nil
		}
		return "", false, statErr
	}
	if info.IsDir() {
		return "", false, nil
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		return "", false, readErr
	}
	return BytesDigest(data), true, nil
}

// CountDiffLines returns total insertions + deletions between baseSHA and endSHA
// using `git diff --numstat`, ignoring binary entries ("-") and paths matching excludePrefixes.
func CountDiffLines(ctx context.Context, git GitRunner, repoPath, baseSHA, endSHA string, excludePrefixes ...string) (int, error) {
	baseSHA = strings.TrimSpace(baseSHA)
	endSHA = strings.TrimSpace(endSHA)
	if baseSHA == "" || endSHA == "" {
		return 0, errors.New("baseSHA and endSHA must be non-empty")
	}
	if strings.HasPrefix(baseSHA, "-") || strings.HasPrefix(endSHA, "-") {
		return 0, errors.New("baseSHA and endSHA must not start with '-'")
	}
	if git == nil {
		git = NewExecGitRunner()
	}
	lines, err := git.Lines(ctx, repoPath, "diff", "--numstat", baseSHA+".."+endSHA, "--")
	if err != nil {
		return 0, err
	}
	total := 0
	for _, line := range lines {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		if parts[0] == "-" || parts[1] == "-" {
			continue
		}
		path := filepath.ToSlash(strings.TrimPrefix(parts[2], "./"))
		excluded := false
		for _, prefix := range excludePrefixes {
			p := filepath.ToSlash(strings.TrimPrefix(prefix, "./"))
			if p != "" && strings.HasPrefix(path, p) {
				excluded = true
				break
			}
		}
		if excluded {
			continue
		}
		ins, err1 := strconv.Atoi(parts[0])
		del, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil {
			continue
		}
		total += ins + del
	}
	return total, nil
}
