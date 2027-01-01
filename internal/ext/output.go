package ext

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func outputPath(root, requested string) (string, error) {
	if hasParent(requested) {
		return "", errors.New("output path cannot contain ..")
	}
	if filepath.IsAbs(requested) {
		var err error
		requested, err = filepath.Rel(root, requested)
		if err != nil {
			return "", err
		}
	}
	if !filepath.IsLocal(requested) || filepath.Clean(requested) == "." {
		return "", errors.New("output path must be inside the worktree")
	}
	clean := filepath.Clean(requested)
	if strings.EqualFold(filepath.ToSlash(clean), "docs/agent-workflow/config.json") {
		return "", errors.New("output path cannot target harness configuration")
	}
	for _, component := range strings.Split(filepath.ToSlash(clean), "/") {
		if strings.EqualFold(component, ".git") || strings.EqualFold(component, ".yah.json") || strings.EqualFold(component, ".yah") {
			return "", errors.New("output path cannot target Git or harness configuration")
		}
	}
	return clean, nil
}

// Open each parent by descriptor and compare its identity before proceeding.
// The leaf is created exclusively, so an existing link or file is never followed.
func outputParent(root, relative string, protected ...string) (*os.Root, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	protectedInfo := make([]os.FileInfo, 0, len(protected))
	for _, path := range protected {
		info, err := os.Stat(path)
		if err == nil {
			protectedInfo = append(protectedInfo, info)
		}
	}
	isProtected := func(info os.FileInfo) bool {
		for _, other := range protectedInfo {
			if os.SameFile(info, other) {
				return true
			}
		}
		return false
	}
	if info, err := dir.Stat("."); err != nil || isProtected(info) {
		dir.Close()
		return nil, errors.New("output parent is protected")
	}
	if relative == "." {
		return dir, nil
	}
	for _, part := range strings.Split(filepath.ToSlash(relative), "/") {
		before, err := dir.Lstat(part)
		if err != nil || !before.IsDir() {
			dir.Close()
			return nil, errors.New("output parent must be an existing directory without symlinks")
		}
		next, err := dir.OpenRoot(part)
		dir.Close()
		if err != nil {
			return nil, err
		}
		after, err := next.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			next.Close()
			return nil, errors.New("output parent changed")
		}
		if isProtected(after) {
			next.Close()
			return nil, errors.New("output parent is protected")
		}
		dir = next
	}
	return dir, nil
}

func writeOutput(dir *os.Root, name, data string) error {
	file, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.WriteString(file, data)
	err = errors.Join(err, file.Close())
	if err != nil {
		_ = dir.Remove(name)
	}
	return err
}

type output struct {
	Bytes     int    `json:"bytes"`
	Path      string `json:"path,omitempty"`
	Data      string `json:"data,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

func (s *Service) publish(c Connector, action, requested string, dir *os.Root, data string) ([]byte, error) {
	data = strings.ToValidUTF8(data, "\uFFFD")
	result := output{Bytes: len(data)}
	switch {
	case dir != nil:
		if err := writeOutput(dir, filepath.Base(requested), data); err != nil {
			return nil, err
		}
		result.Path = filepath.Join(s.Root, requested)
	case len(data) > c.outputLimit():
		const spillDir = "yah-ext-out"
		git, err := os.OpenRoot(s.GitDir)
		if err != nil {
			return nil, err
		}
		defer git.Close()
		if err := git.Mkdir(spillDir, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
		spill, err := outputParent(s.GitDir, spillDir)
		if err != nil {
			return nil, err
		}
		defer spill.Close()
		var random [8]byte
		if _, err := rand.Read(random[:]); err != nil {
			return nil, err
		}
		name := time.Now().UTC().Format("20060102T150405.000000000") + "-" + hex.EncodeToString(random[:]) + "-" + c.Name + "-" + action + ".txt"
		if len(name) > 250 {
			name = hex.EncodeToString(random[:]) + ".txt"
		}
		if err := writeOutput(spill, name, data); err != nil {
			return nil, err
		}
		result.Path = filepath.Join(s.GitDir, spillDir, name)
		result.Data = formatSpillPreview(data, result.Path, c.outputLimit())
		result.Truncated = true
	default:
		result.Data = data
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return []byte("<untrusted_connector_output>\n" + string(encoded) + "\n</untrusted_connector_output>\n"), nil
}

// formatSpillPreview builds an ~80% head + ~20% tail preview within limit on UTF-8 rune boundaries,
// falling back to UTF-8-safe head-only truncation when limit is too small for the elided marker.
func formatSpillPreview(data, spillPath string, limit int) string {
	headOnly := func() string {
		if limit <= 0 {
			return ""
		}
		n := min(limit, len(data))
		for n > 0 && !utf8.RuneStart(data[n]) {
			n--
		}
		return data[:n]
	}

	maxOffsetWidth := len(strconv.Itoa(len(data)))
	// "\n[elided: bytes .., full output in ]\n" has 37 bytes.
	const markerFixedLen = len("\n[elided: bytes .., full output in ]\n")
	maxMarkerLen := markerFixedLen + 2*maxOffsetWidth + len(spillPath)
	avail := limit - maxMarkerLen
	if avail < 2 {
		return headOnly()
	}

	headBudget := avail * 80 / 100
	tailBudget := avail - headBudget

	headEnd := min(headBudget, len(data))
	for headEnd > 0 && !utf8.RuneStart(data[headEnd]) {
		headEnd--
	}

	tailStart := max(len(data)-tailBudget, 0)
	for tailStart < len(data) && !utf8.RuneStart(data[tailStart]) {
		tailStart++
	}

	if headEnd == 0 || tailStart >= len(data) || headEnd >= tailStart {
		return headOnly()
	}

	marker := fmt.Sprintf("\n[elided: bytes %d..%d, full output in %s]\n", headEnd, tailStart, spillPath)
	return data[:headEnd] + marker + data[tailStart:]
}
