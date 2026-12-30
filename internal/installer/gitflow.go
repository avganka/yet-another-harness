package installer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"yah/internal/core"
	"yah/internal/guardrails"
)

func PrimaryBranch(root string) string {
	if cfg, err := core.LoadGateConfig(root); err == nil && cfg.Git != nil && cfg.Git.DefaultBranch != "" {
		return cfg.Git.DefaultBranch
	}
	if branch := inspectRepoGit(root).defaultBranch; branch != "" {
		return branch
	}
	return "main"
}

// PrimaryBranchForPreset returns the primary release branch for root, avoiding
// collisions with intermediate/task branches of the selected preset.
func PrimaryBranchForPreset(root, preset string) string {
	primary := strings.TrimSpace(PrimaryBranch(root))
	if !isPresetReservedBranch(preset, primary) {
		return primary
	}
	if _, commonDir, ok := guardrails.ResolveGitDirsNoGit(root); ok {
		remotes, _, _, _ := parseGitConfigNoGit(filepath.Join(commonDir, "config"))
		remote := "origin"
		if len(remotes) > 0 && !slices.Contains(remotes, "origin") {
			remote = remotes[0]
		}
		localRefs, remoteRefs, _ := readGitRefsNoGit(commonDir, remote)
		for _, cand := range []string{"main", "master"} {
			if slices.Contains(localRefs, cand) || slices.Contains(remoteRefs, cand) {
				return cand
			}
		}
	}
	return "main"
}

func isPresetReservedBranch(preset, branch string) bool {
	b := strings.TrimSpace(branch)
	if b == "" {
		return true
	}
	if b == "feature" || strings.HasPrefix(b, "feature/") || b == "hotfix" || strings.HasPrefix(b, "hotfix/") {
		return true
	}
	switch preset {
	case "gitflow":
		return b == "develop" || b == "release" || strings.HasPrefix(b, "release/")
	case "env":
		return b == "dev" || b == "stage"
	case "release":
		return b == "release" || strings.HasPrefix(b, "release/")
	}
	return false
}

// GitFlowPreset builds only naming and routing fields. Existing push/finish policies survive installation.
func GitFlowPreset(name, primary string, tickets bool) (map[string]any, error) {
	primary = strings.TrimSpace(primary)
	if isPresetReservedBranch(name, primary) {
		primary = "main"
	}
	fields := map[string]any{"default_branch": primary}
	suffix := "{slug}"
	if tickets {
		suffix = "{ticket}-{slug}"
	}
	if name == "trunk" {
		if tickets {
			fields["branch_template"] = "feature/" + suffix
		}
		return fields, nil
	}
	branches := map[string]core.BranchConfig{primary: {Tags: "v*"}}
	var into string
	var backport []string
	switch name {
	case "release":
		branches["release"] = core.BranchConfig{Branch: "release/v*", From: primary, MergeTo: []string{primary}}
		into = "release"
		backport = []string{"release"}
	case "gitflow":
		branches["develop"] = core.BranchConfig{}
		branches["release"] = core.BranchConfig{Branch: "release/v*", From: "develop", MergeTo: []string{primary, "develop"}}
		into = "develop"
		backport = []string{"develop"}
	case "env":
		branches[primary] = core.BranchConfig{}
		branches["stage"] = core.BranchConfig{MergeTo: []string{primary}}
		branches["dev"] = core.BranchConfig{MergeTo: []string{"stage"}}
		into = "dev"
		backport = []string{"stage", "dev"}
	default:
		return nil, fmt.Errorf("неизвестный --git-flow %q, выбери trunk, release, gitflow или env", name)
	}
	branches["feature"] = core.BranchConfig{Branch: "feature/" + suffix, Into: into, Default: true}
	branches["hotfix"] = core.BranchConfig{Branch: "hotfix/" + suffix, Into: primary, Backport: backport}
	if err := (core.GitConfig{Branches: branches}).Validate(); err != nil {
		return nil, err
	}
	fields["branches"] = branches
	return fields, nil
}

func MergePreset(raw, fields map[string]any) {
	g, _ := raw["git"].(map[string]any)
	if g == nil {
		g = map[string]any{}
	}
	delete(g, "branches")
	delete(g, "branch_template")
	for k, v := range fields {
		g[k] = v
	}
	raw["git"] = g
}

func presetConfig(root, name string) ([]byte, error) {
	raw := map[string]any{}
	data, err := os.ReadFile(filepath.Join(root, ".yah.json"))
	if err == nil {
		if err = json.Unmarshal(data, &raw); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	cfg, err := core.LoadGateConfig(root)
	if err != nil {
		return nil, err
	}
	fields, err := GitFlowPreset(name, PrimaryBranchForPreset(root, name), cfg.EffectiveGit().RequireTicketInBranch)
	if err != nil {
		return nil, err
	}
	MergePreset(raw, fields)
	out, err := json.MarshalIndent(raw, "", "  ")
	return append(out, '\n'), err
}
