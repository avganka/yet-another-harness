package installer

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ClaudeBridgeStatus describes the state of CLAUDE.md relative to AGENTS.md.
type ClaudeBridgeStatus string

const (
	ClaudeBridgeAbsent     ClaudeBridgeStatus = "absent"
	ClaudeBridgeConnected  ClaudeBridgeStatus = "connected"
	ClaudeBridgeShadowing  ClaudeBridgeStatus = "shadowing"
	ClaudeBridgeNonRegular ClaudeBridgeStatus = "non_regular"
)

// EnsureWorktreeInclude creates .worktreeinclude from entries if it does not exist.
// Existing .worktreeinclude files (and symlinks/directories) are never overwritten.
func EnsureWorktreeInclude(root string, entries []string) (bool, error) {
	dst := filepath.Join(root, ".worktreeinclude")
	if _, err := os.Lstat(dst); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}

	seen := make(map[string]struct{}, len(entries))
	cleaned := make([]string, 0, len(entries))
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if _, ok := seen[entry]; ok {
			continue
		}
		seen[entry] = struct{}{}
		cleaned = append(cleaned, entry)
	}
	if len(cleaned) == 0 {
		return false, nil
	}

	content := strings.Join(cleaned, "\n") + "\n"
	if err := writeAtomic(dst, []byte(content)); err != nil {
		return false, err
	}
	return true, nil
}

// InspectClaudeBridge checks whether CLAUDE.md exists and imports @AGENTS.md.
func InspectClaudeBridge(root string) (ClaudeBridgeStatus, error) {
	return inspectBridgeFile(root, "CLAUDE.md")
}

// InspectGeminiBridge checks whether GEMINI.md exists and imports @AGENTS.md.
func InspectGeminiBridge(root string) (ClaudeBridgeStatus, error) {
	return inspectBridgeFile(root, "GEMINI.md")
}

func inspectBridgeFile(root, filename string) (ClaudeBridgeStatus, error) {
	p := filepath.Join(root, filename)
	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return ClaudeBridgeAbsent, nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return ClaudeBridgeNonRegular, nil
	}

	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	text := string(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}))
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "@AGENTS.md" {
			return ClaudeBridgeConnected, nil
		}
	}
	return ClaudeBridgeShadowing, nil
}

// EnsureClaudeBridge idempotently connects CLAUDE.md to @AGENTS.md without
// overwriting existing user instructions.
func EnsureClaudeBridge(root string) (bool, string, error) {
	status, err := InspectClaudeBridge(root)
	if err != nil {
		return false, "", err
	}
	p := filepath.Join(root, "CLAUDE.md")

	switch status {
	case ClaudeBridgeAbsent:
		if err := writeAtomic(p, []byte("@AGENTS.md\n")); err != nil {
			return false, "", err
		}
		return true, "created", nil
	case ClaudeBridgeConnected:
		return false, "already_connected", nil
	case ClaudeBridgeShadowing:
		data, err := os.ReadFile(p)
		if err != nil {
			return false, "", err
		}
		var out bytes.Buffer
		if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
			out.Write(data[:3])
			data = data[3:]
		}
		out.WriteString("@AGENTS.md\n\n")
		out.Write(data)
		if err := writeAtomic(p, out.Bytes()); err != nil {
			return false, "", err
		}
		return true, "prepended", nil
	case ClaudeBridgeNonRegular:
		return false, "non_regular", fmt.Errorf("CLAUDE.md не является обычным файлом (пропущено без перезаписи)")
	default:
		return false, "", fmt.Errorf("неизвестный статус CLAUDE.md: %s", status)
	}
}
