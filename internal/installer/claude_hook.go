package installer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// ClaudeHookStatus describes the state of the Claude Code SessionStart compact hook in .claude/settings.json.
type ClaudeHookStatus string

const (
	ClaudeHookAbsent      ClaudeHookStatus = "absent"
	ClaudeHookConnected   ClaudeHookStatus = "connected"
	ClaudeHookMissing     ClaudeHookStatus = "missing"
	ClaudeHookNonRegular  ClaudeHookStatus = "non_regular"
	ClaudeHookInvalidJSON ClaudeHookStatus = "invalid_json"

	claudeSessionStartCommand = "yah flow status --reorient"
)

// InspectClaudeSessionStartHook checks whether .claude/settings.json has the compact SessionStart hook.
func InspectClaudeSessionStartHook(root string) (ClaudeHookStatus, error) {
	claudeDir := filepath.Join(root, ".claude")
	if info, err := os.Lstat(claudeDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return ClaudeHookNonRegular, nil
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}

	p := filepath.Join(claudeDir, "settings.json")
	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return ClaudeHookAbsent, nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return ClaudeHookNonRegular, nil
	}

	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	var rootObj map[string]any
	if err := json.Unmarshal(data, &rootObj); err != nil || rootObj == nil {
		return ClaudeHookInvalidJSON, nil
	}
	if hasClaudeSessionStartHook(rootObj) {
		return ClaudeHookConnected, nil
	}
	return ClaudeHookMissing, nil
}

// EnsureClaudeSessionStartHook idempotently merges the compact SessionStart hook into .claude/settings.json.
func EnsureClaudeSessionStartHook(root string, dryRun bool) (bool, error) {
	claudeDir := filepath.Join(root, ".claude")
	if info, err := os.Lstat(claudeDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false, fmt.Errorf("%s не является обычной директорией", claudeDir)
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}

	p := filepath.Join(claudeDir, "settings.json")
	rootObj := map[string]any{}

	info, err := os.Lstat(p)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return false, fmt.Errorf("%s не является обычным файлом", p)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return false, err
		}
		if err := json.Unmarshal(data, &rootObj); err != nil || rootObj == nil {
			if err == nil {
				err = fmt.Errorf("ожидался JSON-объект")
			}
			return false, fmt.Errorf("невалидный JSON в %s: %w", p, err)
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}

	if hasClaudeSessionStartHook(rootObj) {
		return false, nil
	}

	hooksObj, err := ensureObjectField(rootObj, "hooks")
	if err != nil {
		return false, fmt.Errorf("некорректное поле hooks в %s: %w", p, err)
	}
	sessionStart, err := ensureSliceField(hooksObj, "SessionStart")
	if err != nil {
		return false, fmt.Errorf("некорректное поле hooks.SessionStart в %s: %w", p, err)
	}

	newHook := map[string]any{
		"type":    "command",
		"command": claudeSessionStartCommand,
	}

	mergedIntoExisting := false
	for _, rawEntry := range sessionStart {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}
		matcher, _ := entry["matcher"].(string)
		if matcher != "compact" {
			continue
		}
		entryHooks, err := ensureSliceField(entry, "hooks")
		if err != nil {
			return false, fmt.Errorf("некорректное поле hooks в записи SessionStart: %w", err)
		}
		entry["hooks"] = append(entryHooks, newHook)
		mergedIntoExisting = true
		break
	}
	if !mergedIntoExisting {
		sessionStart = append(sessionStart, map[string]any{
			"matcher": "compact",
			"hooks":   []any{newHook},
		})
	}
	hooksObj["SessionStart"] = sessionStart
	rootObj["hooks"] = hooksObj

	if dryRun {
		return true, nil
	}

	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		return false, err
	}
	encoded, err := json.MarshalIndent(rootObj, "", "  ")
	if err != nil {
		return false, err
	}
	encoded = append(encoded, '\n')
	if err := writeAtomic(p, encoded); err != nil {
		return false, err
	}
	return true, nil
}

func hasClaudeSessionStartHook(rootObj map[string]any) bool {
	hooksRaw, ok := rootObj["hooks"]
	if !ok {
		return false
	}
	hooksObj, ok := hooksRaw.(map[string]any)
	if !ok {
		return false
	}
	ssRaw, ok := hooksObj["SessionStart"]
	if !ok {
		return false
	}
	ssList, ok := ssRaw.([]any)
	if !ok {
		return false
	}
	for _, rawEntry := range ssList {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}
		matcher, _ := entry["matcher"].(string)
		if matcher != "compact" {
			continue
		}
		entryHooks, ok := entry["hooks"].([]any)
		if !ok {
			continue
		}
		for _, rawHook := range entryHooks {
			hookObj, ok := rawHook.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := hookObj["type"].(string)
			cmd, _ := hookObj["command"].(string)
			if typ == "command" && cmd == claudeSessionStartCommand {
				return true
			}
		}
	}
	return false
}

func ensureObjectField(parent map[string]any, key string) (map[string]any, error) {
	raw, ok := parent[key]
	if !ok || raw == nil {
		m := map[string]any{}
		parent[key] = m
		return m, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("ожидался JSON-объект")
	}
	return m, nil
}

func ensureSliceField(parent map[string]any, key string) ([]any, error) {
	raw, ok := parent[key]
	if !ok || raw == nil {
		return []any{}, nil
	}
	s, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("ожидался JSON-массив")
	}
	return s, nil
}

func hasClaudeProjectMarkers(root string) bool {
	if _, err := os.Lstat(filepath.Join(root, "CLAUDE.md")); err == nil {
		return true
	}
	if _, err := os.Lstat(filepath.Join(root, ".claude")); err == nil {
		return true
	}
	return false
}
