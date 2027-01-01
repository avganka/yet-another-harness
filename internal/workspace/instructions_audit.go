package workspace

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var instructionFileNames = map[string]bool{
	"AGENTS.md": true,
	"CLAUDE.md": true,
	"GEMINI.md": true,
}

var auditSkipDirs = map[string]bool{
	".git":         true,
	"repos":        true,
	"docs":         true,
	".agents":      true,
	"node_modules": true,
	"vendor":       true,
	".yah":         true,
}

var conflictMarkers = []string{
	"<!-- yah:start -->",
	"<!-- yah:begin -->",
	"role-orchestrator.md",
	"yah doc orchestrator",
}

// NestedInstructionFinding describes an AGENTS.md/CLAUDE.md/GEMINI.md file found
// inside a registered service or a non-service workspace subdirectory.
type NestedInstructionFinding struct {
	Path     string   `json:"path"`
	File     string   `json:"file"`
	Scope    string   `json:"scope,omitempty"`
	Repo     string   `json:"repo,omitempty"`
	Conflict bool     `json:"conflict"`
	Markers  []string `json:"markers,omitempty"`
}

func scanInstructionFiles(root, scope, repo string, maxDepth int, extraSkip map[string]bool) []NestedInstructionFinding {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return nil
	}

	var findings []NestedInstructionFinding
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "." {
			return nil
		}
		depth := strings.Count(relSlash, "/") + 1
		name := d.Name()

		if d.IsDir() {
			if strings.HasPrefix(name, ".") || auditSkipDirs[name] || extraSkip[name] || depth >= maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		// Skip root-level files when scanning workspace subdirs (root AGENTS.md/CLAUDE.md/GEMINI.md are top-level).
		if scope == "workspace_subdir" && depth <= 1 {
			return nil
		}
		if depth > maxDepth || !instructionFileNames[name] {
			return nil
		}
		linfo, lerr := os.Lstat(path)
		if lerr != nil || !linfo.Mode().IsRegular() {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		text := string(data)
		var matched []string
		for _, m := range conflictMarkers {
			if strings.Contains(text, m) {
				matched = append(matched, m)
			}
		}
		findings = append(findings, NestedInstructionFinding{
			Path:     relSlash,
			File:     name,
			Scope:    scope,
			Repo:     repo,
			Conflict: len(matched) > 0,
			Markers:  matched,
		})
		return nil
	})
	sort.Slice(findings, func(i, j int) bool {
		return findings[i].Path < findings[j].Path
	})
	return findings
}

// AuditWorkspaceInstructions collects nested AGENTS.md/CLAUDE.md/GEMINI.md findings
// across registered services (from idx) and non-service subdirectories of workspaceRoot.
func AuditWorkspaceInstructions(workspaceRoot string, cfg Config, idx Index) []NestedInstructionFinding {
	var all []NestedInstructionFinding
	names := make([]string, 0, len(idx.Repos))
	for name := range idx.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, f := range idx.Repos[name].InstructionFiles {
			f.Scope = "service"
			f.Repo = name
			all = append(all, f)
		}
	}

	extraSkip := map[string]bool{}
	if reposDir := strings.TrimSpace(cfg.ReposDir); reposDir != "" {
		top := strings.Split(filepath.ToSlash(reposDir), "/")[0]
		if top != "" && top != "." {
			extraSkip[top] = true
		}
	}
	all = append(all, scanInstructionFiles(resolveClean(workspaceRoot), "workspace_subdir", "", 3, extraSkip)...)
	return all
}
