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
	var rootObj map[string]json.RawMessage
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
	rootObj := map[string]json.RawMessage{}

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

	hooksObj, err := ensureRawObjectField(rootObj, "hooks")
	if err != nil {
		return false, fmt.Errorf("некорректное поле hooks в %s: %w", p, err)
	}
	sessionStart, err := ensureRawSliceField(hooksObj, "SessionStart")
	if err != nil {
		return false, fmt.Errorf("некорректное поле hooks.SessionStart в %s: %w", p, err)
	}

	newHookBytes, err := marshalJSONNoEscape(map[string]string{
		"type":    "command",
		"command": claudeSessionStartCommand,
	})
	if err != nil {
		return false, err
	}
	newHookRaw := json.RawMessage(newHookBytes)

	mergedIntoExisting := false
	for i, rawEntry := range sessionStart {
		var entry map[string]json.RawMessage
		if json.Unmarshal(rawEntry, &entry) != nil || entry == nil {
			continue
		}
		matcher, _ := rawStringValue(entry["matcher"])
		if matcher != "compact" {
			continue
		}
		entryHooks, err := ensureRawSliceField(entry, "hooks")
		if err != nil {
			return false, fmt.Errorf("некорректное поле hooks в записи SessionStart: %w", err)
		}
		entryHooks = append(entryHooks, newHookRaw)
		if err := setJSONField(entry, "hooks", entryHooks); err != nil {
			return false, err
		}
		entryBytes, err := marshalJSONNoEscape(entry)
		if err != nil {
			return false, err
		}
		sessionStart[i] = json.RawMessage(entryBytes)
		mergedIntoExisting = true
		break
	}
	if !mergedIntoExisting {
		entryBytes, err := marshalJSONNoEscape(map[string]any{
			"matcher": "compact",
			"hooks":   []json.RawMessage{newHookRaw},
		})
		if err != nil {
			return false, err
		}
		sessionStart = append(sessionStart, json.RawMessage(entryBytes))
	}
	if err := setJSONField(hooksObj, "SessionStart", sessionStart); err != nil {
		return false, err
	}
	if err := setJSONField(rootObj, "hooks", hooksObj); err != nil {
		return false, err
	}

	if dryRun {
		return true, nil
	}

	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		return false, err
	}
	encoded, err := marshalJSONNoEscapeIndent(rootObj)
	if err != nil {
		return false, err
	}
	encoded = append(encoded, '\n')
	if err := writeAtomic(p, encoded); err != nil {
		return false, err
	}
	return true, nil
}

func hasClaudeSessionStartHook(rootObj map[string]json.RawMessage) bool {
	hooksRaw, ok := rootObj["hooks"]
	if !ok {
		return false
	}
	var hooksObj map[string]json.RawMessage
	if json.Unmarshal(hooksRaw, &hooksObj) != nil || hooksObj == nil {
		return false
	}
	ssRaw, ok := hooksObj["SessionStart"]
	if !ok {
		return false
	}
	var ssList []json.RawMessage
	if json.Unmarshal(ssRaw, &ssList) != nil {
		return false
	}
	for _, rawEntry := range ssList {
		var entry map[string]json.RawMessage
		if json.Unmarshal(rawEntry, &entry) != nil || entry == nil {
			continue
		}
		matcher, _ := rawStringValue(entry["matcher"])
		if matcher != "compact" {
			continue
		}
		var entryHooks []json.RawMessage
		if json.Unmarshal(entry["hooks"], &entryHooks) != nil {
			continue
		}
		for _, rawHook := range entryHooks {
			var hookObj map[string]json.RawMessage
			if json.Unmarshal(rawHook, &hookObj) != nil || hookObj == nil {
				continue
			}
			typ, _ := rawStringValue(hookObj["type"])
			cmd, _ := rawStringValue(hookObj["command"])
			if typ == "command" && cmd == claudeSessionStartCommand {
				return true
			}
		}
	}
	return false
}

func ensureRawObjectField(parent map[string]json.RawMessage, key string) (map[string]json.RawMessage, error) {
	raw, ok := parent[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return map[string]json.RawMessage{}, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, fmt.Errorf("ожидался JSON-объект")
	}
	return m, nil
}

func ensureRawSliceField(parent map[string]json.RawMessage, key string) ([]json.RawMessage, error) {
	raw, ok := parent[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return []json.RawMessage{}, nil
	}
	var s []json.RawMessage
	if err := json.Unmarshal(raw, &s); err != nil || s == nil {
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
