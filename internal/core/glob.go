package core

import (
	"path"
	"path/filepath"
	"strings"
)

// MatchPathGlob matches a slash-separated relative path against a glob pattern
// supporting '*', '?', and '**' (zero or more directory segments).
func MatchPathGlob(pattern, target string) bool {
	p := normalizeGlobPath(pattern)
	t := normalizeGlobPath(target)
	if p == "" || t == "" {
		return false
	}
	pSegs := strings.Split(p, "/")
	tSegs := strings.Split(t, "/")
	return matchSegments(pSegs, tSegs)
}

func normalizeGlobPath(s string) string {
	s = filepath.ToSlash(strings.TrimSpace(s))
	s = path.Clean(s)
	if s == "." || s == "/" || s == ".." || strings.HasPrefix(s, "../") {
		return ""
	}
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimPrefix(s, "/")
	return strings.TrimSuffix(s, "/")
}

func matchSegments(pSegs, tSegs []string) bool {
	if len(pSegs) == 0 {
		return len(tSegs) == 0
	}
	if pSegs[0] == "**" {
		// "**" matches zero or more segments.
		for len(pSegs) > 1 && pSegs[1] == "**" {
			pSegs = pSegs[1:]
		}
		if len(pSegs) == 1 {
			return true
		}
		for i := 0; i <= len(tSegs); i++ {
			if matchSegments(pSegs[1:], tSegs[i:]) {
				return true
			}
		}
		return false
	}
	if len(tSegs) == 0 {
		return false
	}
	matched, err := path.Match(pSegs[0], tSegs[0])
	if err != nil || !matched {
		return false
	}
	return matchSegments(pSegs[1:], tSegs[1:])
}
