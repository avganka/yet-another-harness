package core

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// BuiltinPacks lists the domain/tech packs shipped embedded inside yah.
var BuiltinPacks = []string{"android", "backend", "devops", "frontend", "ios"}

// BuiltinPackSkills maps built-in domain packs to their canonical domain skill directory name.
var BuiltinPackSkills = map[string]string{
	"backend":  "backend-safety",
	"frontend": "ui-design",
}

// PackSkill returns the canonical domain skill name for a pack, if one exists.
func PackSkill(pack string) (string, bool) {
	skill, ok := BuiltinPackSkills[strings.ToLower(strings.TrimSpace(pack))]
	return skill, ok
}

var packNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// IsBuiltinPack reports whether name is one of the built-in domain packs.
func IsBuiltinPack(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	for _, b := range BuiltinPacks {
		if b == n {
			return true
		}
	}
	return false
}

// NormalizePacks parses, validates, deduplicates and deterministically sorts pack names.
// Items may be comma-separated (e.g. "frontend,backend").
// If allowAuto is false, the special keyword "auto" is rejected.
func NormalizePacks(raw []string, allowAuto bool) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	hasAuto := false
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			name := strings.ToLower(strings.TrimSpace(part))
			if name == "" {
				continue
			}
			if name == "auto" {
				if !allowAuto {
					return nil, fmt.Errorf("недопустимый пак %q: укажи конкретный пак (%s) или свой кастомный пак", name, strings.Join(BuiltinPacks, ", "))
				}
				hasAuto = true
				continue
			}
			if !packNameRe.MatchString(name) {
				return nil, fmt.Errorf("недопустимое имя пака %q: используй строчные латинские буквы, цифры, '-' или '_'", part)
			}
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	if hasAuto && len(out) > 0 {
		return nil, fmt.Errorf("в packs нельзя смешивать \"auto\" с конкретными паками (%s)", strings.Join(out, ", "))
	}
	if hasAuto {
		return []string{"auto"}, nil
	}
	sort.Strings(out)
	return out, nil
}

// IsAutoPacks reports whether packs represents the "auto" detection setting.
func IsAutoPacks(packs []string) bool {
	return len(packs) == 1 && strings.EqualFold(strings.TrimSpace(packs[0]), "auto")
}

// MergePacks combines multiple pack slices, ignoring empty entries and "auto",
// returning a deduplicated sorted slice.
func MergePacks(lists ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range lists {
		for _, item := range list {
			name := strings.ToLower(strings.TrimSpace(item))
			if name == "" || name == "auto" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// HasPack reports whether target is present in packs.
func HasPack(packs []string, target string) bool {
	want := strings.ToLower(strings.TrimSpace(target))
	for _, p := range packs {
		if strings.ToLower(strings.TrimSpace(p)) == want {
			return true
		}
	}
	return false
}

// RememberPacks persists explicit feature packs in FlowState under lock.
func RememberPacks(ctx context.Context, store StateStore, root, slug string, packs []string) error {
	if store == nil || len(packs) == 0 {
		return nil
	}
	norm, err := NormalizePacks(packs, false)
	if err != nil || len(norm) == 0 {
		return err
	}
	return store.WithLock(ctx, root, slug, func(s *FlowState, save func(string) error) error {
		merged := MergePacks(s.Packs, norm)
		s.Packs = merged
		return save(s.EffectiveStage())
	})
}

// ExtractPackSection extracts the markdown section `## <Role>` (case-insensitive)
// from a pack document. Returns "" if no matching section exists.
func ExtractPackSection(content, role string) string {
	want := strings.ToLower(strings.TrimSpace(role))
	if want == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	collecting := false
	var buf []string
	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			heading := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "## ")))
			// Allow headings like "## Planner" or "## Planner (extra)".
			firstWord := heading
			if idx := strings.IndexAny(heading, " \t(:—-"); idx >= 0 {
				firstWord = heading[:idx]
			}
			if collecting {
				break
			}
			if heading == want || firstWord == want {
				collecting = true
				continue
			}
		} else if collecting {
			buf = append(buf, line)
		}
	}
	return strings.TrimSpace(strings.Join(buf, "\n"))
}
