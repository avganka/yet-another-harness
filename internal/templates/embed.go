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

// ReadDoc loads an embedded template file by its relative project path (e.g. "docs/agent-workflow/role-builder.md").
func ReadDoc(rel string) (string, bool) {
	clean := strings.TrimLeft(path.Clean(rel), "/")
	data, err := embeddedFS.ReadFile("files/" + clean)
	if err != nil {
		return "", false
	}
	return string(data), true
}

// Files returns {relPath: content} for installation (single-repo or multi-repo workspace).
func Files(workspaceMode bool) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(embeddedFS, "files", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, "files/")
		if !includedInInstall(rel, workspaceMode) {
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

func includedInInstall(rel string, workspaceMode bool) bool {
	// Built-in domain packs live embedded inside yah (no repo clutter on install/sync);
	// projects can still create docs/agent-workflow/packs/<name>.md locally to override or extend.
	if strings.HasPrefix(rel, "docs/agent-workflow/packs/") {
		return false
	}
	if !workspaceMode && rel == "docs/agent-workflow/workspace-services-guide.md" {
		return false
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
	if cur, err := Files(true); err == nil {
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
