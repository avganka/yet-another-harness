package templates

import (
	"embed"
	"io/fs"
	"path"
	"sort"
	"strings"

	"yah/internal/core"
)

//go:embed all:files previous-workflow.txt
var embeddedFS embed.FS

// Profile identifies an installation bundle.
type Profile string

const (
	ProfileMinimal  Profile = "minimal"
	ProfileStandard Profile = "standard"
	ProfileFull     Profile = "full"
)

// ParseProfile validates a profile name (empty defaults to standard).
func ParseProfile(raw string, workspaceMode bool) (Profile, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "" {
		if workspaceMode {
			return ProfileFull, nil
		}
		return ProfileStandard, nil
	}
	switch Profile(p) {
	case ProfileMinimal, ProfileStandard, ProfileFull:
		return Profile(p), nil
	default:
		return "", core.Require(false, "Неизвестный профиль: "+raw+". Доступны: minimal, standard, full.")
	}
}

var (
	minimalExcludedSkills = map[string]bool{
		"ui-design":    true,
		"de-slop":      true,
		"test-cull":    true,
		"project-init": true,
		"retro":        true,
		"migrate":      true,
	}
	minimalExcludedDocs = map[string]bool{
		"docs/agent-workflow/ADR-FORMAT.md":              true,
		"docs/agent-workflow/ARCHITECTURE-TEMPLATE.md":   true,
		"docs/agent-workflow/GLOSSARY-FORMAT.md":         true,
		"docs/agent-workflow/workspace-services-guide.md": true,
	}
	standardExcludedDocs = map[string]bool{
		"docs/agent-workflow/workspace-services-guide.md": true,
	}
)

// ReadDoc loads an embedded template file by its relative project path (e.g. "docs/agent-workflow/role-builder.md").
func ReadDoc(rel string) (string, bool) {
	clean := strings.TrimLeft(path.Clean(rel), "/")
	data, err := embeddedFS.ReadFile("files/" + clean)
	if err != nil {
		return "", false
	}
	return string(data), true
}

// FilesForProfile returns {relPath: content} for the selected installation profile.
func FilesForProfile(profile Profile) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(embeddedFS, "files", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, "files/")
		if !includedInProfile(rel, profile) {
			return nil
		}
		data, err := embeddedFS.ReadFile(p)
		if err != nil {
			return err
		}
		out[rel] = data
		return nil
	})
	return out, err
}

func includedInProfile(rel string, profile Profile) bool {
	// Built-in domain packs live embedded inside yah (no repo clutter on install/sync);
	// projects can still create docs/agent-workflow/packs/<name>.md locally to override or extend.
	if strings.HasPrefix(rel, "docs/agent-workflow/packs/") {
		return false
	}
	if profile == ProfileFull {
		return true
	}
	if profile == ProfileStandard {
		return !standardExcludedDocs[rel]
	}
	// ProfileMinimal
	if minimalExcludedDocs[rel] {
		return false
	}
	if strings.HasPrefix(rel, ".agents/skills/") {
		parts := strings.Split(rel, "/")
		if len(parts) >= 3 && minimalExcludedSkills[parts[2]] {
			return false
		}
	}
	return true
}

// PreviousHashes returns {relPath: {sha256: true}} for all known historical template
// versions (including legacy Python scripts for safe upgrade cleanup).
func PreviousHashes() map[string]map[string]bool {
	hashes := map[string]map[string]bool{}
	record := func(rel, dig string) {
		if rel == "" || dig == "" {
			return
		}
		if hashes[rel] == nil {
			hashes[rel] = map[string]bool{}
		}
		hashes[rel][dig] = true
	}

	if data, err := embeddedFS.ReadFile("previous-workflow.txt"); err == nil {
		for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			parts := strings.SplitN(strings.TrimSpace(line), " ", 2)
			if len(parts) == 2 {
				record(strings.TrimSpace(parts[1]), strings.TrimSpace(parts[0]))
			}
		}
	}
	// Also record current embedded template hashes as known versions.
	if cur, err := FilesForProfile(ProfileFull); err == nil {
		for rel, content := range cur {
			record(rel, core.BytesDigest(content))
		}
	}
	return hashes
}

// RenderInstalledManifest produces the sorted "<sha256> <relPath>\n" content of installed-files.txt.
func RenderInstalledManifest(files map[string][]byte) []byte {
	keys := make([]string, 0, len(files))
	for rel := range files {
		if rel == "AGENTS.md" || rel == "docs/agent-workflow/installed-files.txt" {
			continue
		}
		keys = append(keys, rel)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, rel := range keys {
		b.WriteString(core.BytesDigest(files[rel]))
		b.WriteByte(' ')
		b.WriteString(rel)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// LegacyPythonFiles lists old Python engine scripts removed automatically during upgrade if unmodified.
var LegacyPythonFiles = []string{
	"docs/agent-workflow/feature_role.py",
	"docs/agent-workflow/feature_worktree.py",
	"docs/agent-workflow/finish.py",
	"docs/agent-workflow/flow.py",
	"docs/agent-workflow/gates.py",
	"docs/agent-workflow/orca_cli.py",
	"docs/agent-workflow/planner_question.py",
	"docs/agent-workflow/preview.py",
	"docs/agent-workflow/slop_check.py",
	"docs/agent-workflow/workspace.py",
}
