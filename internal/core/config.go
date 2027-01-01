package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ConventionalCommitPattern is the built-in regex for commit_preset="conventional".
const ConventionalCommitPattern = `^(feat|fix|docs|style|refactor|perf|test|build|ci|chore|revert)(\([a-zA-Z0-9._/-]+\))?!?: .+`

// PRConfig configures automatic Pull Request / Merge Request creation in finish_mode="pr".
type PRConfig struct {
	Connector     string   `json:"connector,omitempty"`      // required external connector in finish_mode="pr"
	Provider      string   `json:"provider,omitempty"`       // "auto" (default) | "github" | "gitlab"
	Draft         bool     `json:"draft,omitempty"`          // create PR/MR as draft
	TitleTemplate string   `json:"title_template,omitempty"` // e.g. "[{ticket}] {title}"
	Labels        []string `json:"labels,omitempty"`
	Reviewers     []string `json:"reviewers,omitempty"`
	Squash        bool     `json:"squash,omitempty"`        // GitLab publication option; informational hint on GitHub
	DeleteBranch  bool     `json:"delete_branch,omitempty"` // GitLab publication option; informational hint on GitHub
	AutoMerge     bool     `json:"auto_merge,omitempty"`    // enable provider auto-merge pinned to pushed commit SHA (GitHub GraphQL / GitLab MWPS)
}

// GitConfig configures GitFlow, branch/commit naming rules, tracker ticket IDs,
// push policy, and finish/PR behavior inside .yah.json ("git" section).
type GitConfig struct {
	Branches               map[string]BranchConfig `json:"branches,omitempty"`
	raw                    json.RawMessage
	SyncStrategy           string    `json:"sync_strategy,omitempty"`
	DefaultBranch          string    `json:"default_branch,omitempty"`           // default "main"
	ProtectedBranches      []string  `json:"protected_branches,omitempty"`       // extra protected branches/globs e.g. "release/*"
	TicketPattern          string    `json:"ticket_pattern,omitempty"`           // regex e.g. "[A-Z]+-[0-9]+"
	RequireTicketInBranch  bool      `json:"require_ticket_in_branch,omitempty"` // fail gate if branch lacks ticket ID
	RequireTicketInCommit  bool      `json:"require_ticket_in_commit,omitempty"` // fail gate if any commit lacks ticket ID
	BranchTemplate         string    `json:"branch_template,omitempty"`          // default "feature/{slug}"; supports {slug}, {ticket}
	BranchPattern          string    `json:"branch_pattern,omitempty"`           // regex for feature branch name
	CommitPreset           string    `json:"commit_preset,omitempty"`            // "" | "conventional"
	CommitPattern          string    `json:"commit_pattern,omitempty"`           // regex for commit subject (takes precedence over preset)
	CommitExample          string    `json:"commit_example,omitempty"`           // example shown in prompts and gate errors
	PushPolicy             string    `json:"push_policy,omitempty"`              // "deny" (default) | "feature-only" | "allow"
	Remote                 string    `json:"remote,omitempty"`                   // default "origin"
	FetchBeforeBranch      *bool     `json:"fetch_before_branch,omitempty"`      // run git fetch before creating worktree
	WarnBaseOverlap        *bool     `json:"warn_base_overlap,omitempty"`        // warn when target branch has overlapping edits (default true)
	FinishMode             string    `json:"finish_mode,omitempty"`              // "local-merge" (default) | "pr" | "manual"
	MergeStrategy          string    `json:"merge_strategy,omitempty"`           // "no-ff" (default) | "ff-only" | "squash"
	MergeMessageTemplate   string    `json:"merge_message_template,omitempty"`   // default "Merge {slug} into {default_branch}"
	ArtifactsCommitMessage string    `json:"artifacts_commit_message,omitempty"` // default "Record {slug} feature artifacts"
	CommitArtifacts        string    `json:"commit_artifacts,omitempty"`         // "local-only" (default) | "always" | "never"
	PR                     *PRConfig `json:"pr,omitempty"`
	RulesNote              string    `json:"rules_note,omitempty"` // freeform GitFlow summary injected into prompts
}

// ShellHookConfig describes one external project shell hook in .yah.json.
type ShellHookConfig struct {
	Matcher string `json:"matcher,omitempty"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
	OnError string `json:"on_error,omitempty"` // "fail" (default) or "warn"
}

// NormalizeAgentID canonicalizes an agent identifier (e.g. "agy" -> "antigravity").
func NormalizeAgentID(agent string) string {
	a := strings.ToLower(strings.TrimSpace(agent))
	if a == "agy" {
		return "antigravity"
	}
	return a
}

// NormalizeModelEffort splits legacy reasoning suffixes/variants from model IDs
// into canonical (model, effort) pairs for supported agents.
// Explicit non-empty effort takes precedence and still strips the duplicate suffix/variant.
func NormalizeModelEffort(agent, model, effort string) (string, string) {
	a := NormalizeAgentID(agent)
	m := strings.TrimSpace(model)
	e := strings.TrimSpace(effort)

	switch a {
	case "antigravity":
		for _, level := range []string{"low", "medium", "high", "xhigh"} {
			suffix := "-" + level
			if len(m) > len(suffix) && strings.HasSuffix(m, suffix) {
				m = m[:len(m)-len(suffix)]
				if e == "" {
					e = level
				}
				break
			}
		}
	case "opencode":
		if idx := strings.LastIndex(m, "#"); idx > 0 {
			base := strings.TrimSpace(m[:idx])
			variant := strings.TrimSpace(m[idx+1:])
			if base != "" && variant != "" {
				m = base
				if e == "" {
					e = variant
				}
			}
		}
	}
	return m, e
}

// RoleModelConfig specifies a preferred (agent, model, effort) entry for a role
// in Orca runtime (stored in .yah.json under "role_models").
type RoleModelConfig struct {
	Agent  string `json:"agent"`
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

// Validate checks that RoleModelConfig fields do not contain flag-injection characters.
func (r RoleModelConfig) Validate() error {
	if !ValidFlagValue(r.Agent) {
		return fmt.Errorf("role_models: некорректное значение agent: %q", r.Agent)
	}
	if !ValidFlagValue(r.Model) {
		return fmt.Errorf("role_models: некорректное значение model: %q", r.Model)
	}
	if !ValidFlagValue(r.Effort) {
		return fmt.Errorf("role_models: некорректное значение effort: %q", r.Effort)
	}
	return nil
}

// UnmarshalJSON decodes RoleModelConfig and normalizes agent, model, and effort.
func (r *RoleModelConfig) UnmarshalJSON(data []byte) error {
	type alias RoleModelConfig
	var raw alias
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	r.Agent = NormalizeAgentID(raw.Agent)
	r.Model, r.Effort = NormalizeModelEffort(r.Agent, raw.Model, raw.Effort)
	return r.Validate()
}

// RuntimeModelConfig specifies a model (and optional reasoning effort) override
// for CLI runtimes in .yah.json ("runtime_models").
type RuntimeModelConfig struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

// Validate checks that RuntimeModelConfig has a non-empty model and safe flag values.
func (r RuntimeModelConfig) Validate() error {
	m := strings.TrimSpace(r.Model)
	if m == "" {
		return fmt.Errorf("runtime_models: model не может быть пустым")
	}
	if !ValidFlagValue(m) {
		return fmt.Errorf("runtime_models: некорректное значение model: %q", r.Model)
	}
	if !ValidFlagValue(r.Effort) {
		return fmt.Errorf("runtime_models: некорректное значение effort: %q", r.Effort)
	}
	return nil
}

// UnmarshalJSON decodes either a compact "<model>" string or {"model": "...", "effort": "..."}.
func (r *RuntimeModelConfig) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "null" {
		return fmt.Errorf("runtime_models: значение не может быть null")
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		r.Model = strings.TrimSpace(s)
		r.Effort = ""
		return r.Validate()
	}
	type alias RuntimeModelConfig
	var obj alias
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	r.Model = strings.TrimSpace(obj.Model)
	r.Effort = strings.TrimSpace(obj.Effort)
	return r.Validate()
}

// MarshalJSON encodes RuntimeModelConfig as a compact string when effort is empty,
// or as an object when effort is set.
func (r RuntimeModelConfig) MarshalJSON() ([]byte, error) {
	m := strings.TrimSpace(r.Model)
	e := strings.TrimSpace(r.Effort)
	if e == "" {
		return json.Marshal(m)
	}
	return json.Marshal(struct {
		Model  string `json:"model"`
		Effort string `json:"effort"`
	}{
		Model:  m,
		Effort: e,
	})
}

// CouncilMemberConfig specifies one participant for `yah council`.
type CouncilMemberConfig struct {
	Agent  string `json:"agent"`            // "claude" | "codex" | "antigravity" | "opencode" | "manual"
	Model  string `json:"model,omitempty"`  // optional model override
	Effort string `json:"effort,omitempty"` // optional reasoning effort
	Lens   string `json:"lens,omitempty"`   // "critic" | "minimalist" | "architect"
	Name   string `json:"name,omitempty"`   // optional display label
}

// UnmarshalJSON decodes CouncilMemberConfig accepting both canonical "agent" and
// legacy "cli" (including "agy" alias) and normalizing (model, effort).
func (m *CouncilMemberConfig) UnmarshalJSON(data []byte) error {
	var raw struct {
		Agent  string `json:"agent"`
		CLI    string `json:"cli"`
		Model  string `json:"model"`
		Effort string `json:"effort"`
		Lens   string `json:"lens"`
		Name   string `json:"name"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	normAgent := NormalizeAgentID(raw.Agent)
	normCLI := NormalizeAgentID(raw.CLI)
	if normAgent != "" && normCLI != "" && normAgent != normCLI {
		return fmt.Errorf("конфликт полей agent (%q) и cli (%q) в council.members", raw.Agent, raw.CLI)
	}
	if normAgent != "" {
		m.Agent = normAgent
	} else {
		m.Agent = normCLI
	}
	m.Model, m.Effort = NormalizeModelEffort(m.Agent, raw.Model, raw.Effort)
	m.Lens = strings.TrimSpace(raw.Lens)
	m.Name = strings.TrimSpace(raw.Name)
	return nil
}

// CouncilConfig configures the independent multi-model council (`yah council`)
// in .yah.json ("council" section).
type CouncilConfig struct {
	Members        []CouncilMemberConfig `json:"members,omitempty"`
	TimeoutSeconds int                   `json:"timeout_seconds,omitempty"` // default 180
}

// ValidCouncilAgent reports whether agent is a supported council runner (including legacy alias "agy").
func ValidCouncilAgent(agent string) bool {
	switch NormalizeAgentID(agent) {
	case "claude", "codex", "antigravity", "opencode", "manual":
		return true
	}
	return false
}

// ValidCouncilCLI reports whether cli is a supported council runner.
func ValidCouncilCLI(cli string) bool {
	return ValidCouncilAgent(cli)
}

// ValidCouncilLens reports whether lens is a supported council lens.
func ValidCouncilLens(lens string) bool {
	switch strings.ToLower(strings.TrimSpace(lens)) {
	case "critic", "minimalist", "architect":
		return true
	}
	return false
}

// ValidFlagValue rejects leading dashes and control characters in CLI flag values
// (e.g. model / effort) to prevent option injection into child CLI invocations.
func ValidFlagValue(val string) bool {
	v := strings.TrimSpace(val)
	if v == "" {
		return true
	}
	if strings.HasPrefix(v, "-") {
		return false
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ValidCouncilFlagValue rejects leading dashes and control characters in CLI flag values.
func ValidCouncilFlagValue(val string) bool {
	return ValidFlagValue(val)
}

// Validate checks CouncilConfig member agents, lenses, flag values, and timeout bounds.
func (c CouncilConfig) Validate() error {
	if c.TimeoutSeconds < 0 {
		return fmt.Errorf("council.timeout_seconds не может быть отрицательным: %d", c.TimeoutSeconds)
	}
	for i, m := range c.Members {
		if !ValidCouncilAgent(m.Agent) {
			return fmt.Errorf("неизвестный council.members[%d].agent: %q (допустимо: claude, codex, antigravity, opencode, manual)", i, m.Agent)
		}
		if strings.TrimSpace(m.Lens) != "" && !ValidCouncilLens(m.Lens) {
			return fmt.Errorf("неизвестная линза council.members[%d].lens: %q (допустимо: critic, minimalist, architect)", i, m.Lens)
		}
		if !ValidFlagValue(m.Model) {
			return fmt.Errorf("некорректное значение council.members[%d].model: %q", i, m.Model)
		}
		if !ValidFlagValue(m.Effort) {
			return fmt.Errorf("некорректное значение council.members[%d].effort: %q", i, m.Effort)
		}
	}
	return nil
}

// AutoConfig configures Delivery Autopilot in .yah.json ("auto" section).
type AutoConfig struct {
	StopAt        string   `json:"stop_at,omitempty"`        // "accepted" (default) | "draft-pr" | "finish" | "off"
	MaxWallTime   string   `json:"max_wall_time,omitempty"`  // default "30m"
	StepTimeout   string   `json:"step_timeout,omitempty"`   // default "15m"
	MaxDiffFiles  int      `json:"max_diff_files,omitempty"` // 0 = disabled
	EscalatePaths []string `json:"escalate_paths,omitempty"` // path globs incl. "**"
}

// StopAtRank returns strictness rank for stop_at ("off" < "accepted" < "draft-pr" < "finish").
func StopAtRank(stopAt string) int {
	switch strings.ToLower(strings.TrimSpace(stopAt)) {
	case "off":
		return 0
	case "accepted", "":
		return 1
	case "draft-pr":
		return 2
	case "finish":
		return 3
	default:
		return -1
	}
}

// Normalized returns a copy of AutoConfig with defaults applied.
func (a AutoConfig) Normalized() AutoConfig {
	out := a
	out.StopAt = strings.ToLower(strings.TrimSpace(out.StopAt))
	if out.StopAt == "" {
		out.StopAt = "accepted"
	}
	out.MaxWallTime = strings.TrimSpace(out.MaxWallTime)
	if out.MaxWallTime == "" {
		out.MaxWallTime = "30m"
	}
	out.StepTimeout = strings.TrimSpace(out.StepTimeout)
	if out.StepTimeout == "" {
		out.StepTimeout = "15m"
	}
	if len(out.EscalatePaths) > 0 {
		cleaned := make([]string, 0, len(out.EscalatePaths))
		seen := make(map[string]bool, len(out.EscalatePaths))
		for _, p := range out.EscalatePaths {
			p = strings.TrimSpace(p)
			if p != "" && !seen[p] {
				seen[p] = true
				cleaned = append(cleaned, p)
			}
		}
		out.EscalatePaths = cleaned
	}
	return out
}

// Validate checks AutoConfig values and duration syntax.
func (a AutoConfig) Validate() error {
	if s := strings.ToLower(strings.TrimSpace(a.StopAt)); s != "" && StopAtRank(s) < 0 {
		return fmt.Errorf("неизвестное значение auto.stop_at: %q (допустимо: accepted, draft-pr, finish, off)", a.StopAt)
	}
	if wt := strings.TrimSpace(a.MaxWallTime); wt != "" {
		d, err := time.ParseDuration(wt)
		if err != nil || d <= 0 {
			return fmt.Errorf("некорректное значение auto.max_wall_time: %q (ожидается положительная длительность, например 30m)", a.MaxWallTime)
		}
	}
	if st := strings.TrimSpace(a.StepTimeout); st != "" {
		d, err := time.ParseDuration(st)
		if err != nil || d <= 0 {
			return fmt.Errorf("некорректное значение auto.step_timeout: %q (ожидается положительная длительность, например 15m)", a.StepTimeout)
		}
	}
	if a.MaxDiffFiles < 0 {
		return fmt.Errorf("auto.max_diff_files не может быть отрицательным: %d", a.MaxDiffFiles)
	}
	for i, p := range a.EscalatePaths {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("auto.escalate_paths[%d] не может быть пустым", i)
		}
	}
	return nil
}

// MaxWallDuration returns the parsed max_wall_time (default 30m).
func (a AutoConfig) MaxWallDuration() time.Duration {
	n := a.Normalized()
	d, err := time.ParseDuration(n.MaxWallTime)
	if err != nil || d <= 0 {
		return 30 * time.Minute
	}
	return d
}

// StepTimeoutDuration returns the parsed step_timeout (default 15m).
func (a AutoConfig) StepTimeoutDuration() time.Duration {
	n := a.Normalized()
	d, err := time.ParseDuration(n.StepTimeout)
	if err != nil || d <= 0 {
		return 15 * time.Minute
	}
	return d
}

// MergeAutoConfig merges root AutoConfig with optional per-service overrides
// using the strictest-wins policy:
//   - stop_at: off < accepted < draft-pr < finish
//   - max_wall_time / step_timeout: minimum positive duration
//   - max_diff_files: minimum non-zero limit (0 = disabled)
//   - escalate_paths: union of all patterns
func MergeAutoConfig(root AutoConfig, services ...AutoConfig) AutoConfig {
	merged := root.Normalized()
	wallDur := merged.MaxWallDuration()
	stepDur := merged.StepTimeoutDuration()

	seenPaths := make(map[string]bool, len(merged.EscalatePaths))
	for _, p := range merged.EscalatePaths {
		seenPaths[p] = true
	}

	for _, rawSvc := range services {
		svcStop := strings.ToLower(strings.TrimSpace(rawSvc.StopAt))
		if svcStop != "" && StopAtRank(svcStop) >= 0 && StopAtRank(svcStop) < StopAtRank(merged.StopAt) {
			merged.StopAt = svcStop
		}
		if wt := strings.TrimSpace(rawSvc.MaxWallTime); wt != "" {
			if d, err := time.ParseDuration(wt); err == nil && d > 0 && d < wallDur {
				wallDur = d
				merged.MaxWallTime = wt
			}
		}
		if st := strings.TrimSpace(rawSvc.StepTimeout); st != "" {
			if d, err := time.ParseDuration(st); err == nil && d > 0 && d < stepDur {
				stepDur = d
				merged.StepTimeout = st
			}
		}
		if rawSvc.MaxDiffFiles > 0 && (merged.MaxDiffFiles == 0 || rawSvc.MaxDiffFiles < merged.MaxDiffFiles) {
			merged.MaxDiffFiles = rawSvc.MaxDiffFiles
		}
		for _, p := range rawSvc.EscalatePaths {
			p = strings.TrimSpace(p)
			if p != "" && !seenPaths[p] {
				seenPaths[p] = true
				merged.EscalatePaths = append(merged.EscalatePaths, p)
			}
		}
	}
	return merged
}

// CurrentConfigVersion is the latest .yah.json schema version supported by this binary.
const CurrentConfigVersion = 1

// GateConfig represents project-level harness configuration loaded from
// .yah.json or docs/agent-workflow/config.json.
type GateConfig struct {
	ConfigVersion     int                          `json:"config_version,omitempty"`
	EmbeddedDocs      bool                         `json:"embedded_docs,omitempty"`
	Packs             []string                     `json:"packs,omitempty"` // e.g. ["backend"], ["backend","frontend"], ["auto"], or [] to disable auto-detection
	RoutineChecks     []string                     `json:"routine_checks,omitempty"`
	TimeoutSeconds      int                          `json:"timeout_seconds,omitempty"`
	PreviewCommand      string                       `json:"preview_command,omitempty"`
	PreviewURL          string                       `json:"preview_url,omitempty"`
	PreviewReadyTimeout int                          `json:"preview_ready_timeout,omitempty"`
	FreshBuilderOnFix   string                       `json:"fresh_builder_on_fix,omitempty"` // "auto" | "always" | "never"
	FSObservation     string                       `json:"fs_observation,omitempty"`       // "workspace" | "always" | "off"
	Runtime           string                        `json:"runtime,omitempty"`              // "auto" | "orca" | "opencode" | "codex" | "claude" | "manual"
	RuntimeModels     map[string]RuntimeModelConfig `json:"runtime_models,omitempty"`       // optional per-role model/effort override for CLI runtimes
	RoleModels        map[string][]RoleModelConfig  `json:"role_models,omitempty"`          // optional per-role model priority override for Orca
	Council           *CouncilConfig               `json:"council,omitempty"`              // optional multi-model adversarial council settings
	Git               *GitConfig                   `json:"git,omitempty"`                  // optional GitFlow, branch/commit/ticket, push & PR policy
	Auto              *AutoConfig                  `json:"auto,omitempty"`                 // optional Delivery Autopilot settings
	Hooks             map[string][]ShellHookConfig `json:"hooks,omitempty"`
	HasPacks          bool                         `json:"-"`
	HasRoutineChecks  bool                         `json:"-"`
	HasTimeoutSeconds bool                         `json:"-"`
}

// EffectiveAuto returns a normalized AutoConfig with defaults applied.
func (c GateConfig) EffectiveAuto() AutoConfig {
	if c.Auto == nil {
		return (AutoConfig{}).Normalized()
	}
	return c.Auto.Normalized()
}

// EffectiveGit returns a normalized GitConfig with defaults applied.
func (c GateConfig) EffectiveGit() GitConfig {
	var g GitConfig
	if c.Git != nil {
		g = *c.Git
		if c.Git.PR != nil {
			prCopy := *c.Git.PR
			g.PR = &prCopy
		}
	}
	return g.Normalized()
}

// HasGitPolicy reports whether any GitFlow / branch / commit / push / PR policy is configured.
func (c GateConfig) HasGitPolicy() bool { return c.Git != nil }

// Normalized returns a copy of GitConfig with normalized enum values and defaults.
func (g GitConfig) Normalized() GitConfig {
	out := g
	out.DefaultBranch = strings.TrimSpace(out.DefaultBranch)
	if out.DefaultBranch == "" {
		out.DefaultBranch = "main"
	}
	out.BranchTemplate = strings.TrimSpace(out.BranchTemplate)
	if out.BranchTemplate == "" && out.DefaultType() == "" {
		out.BranchTemplate = "feature/{slug}"
	}
	out.TicketPattern = strings.TrimSpace(out.TicketPattern)
	out.BranchPattern = strings.TrimSpace(out.BranchPattern)
	out.CommitPreset = normalizePolicy(out.CommitPreset, "", "conventional")
	out.CommitPattern = strings.TrimSpace(out.CommitPattern)
	out.CommitExample = strings.TrimSpace(out.CommitExample)
	out.PushPolicy = normalizePolicy(out.PushPolicy, "deny", "deny", "feature-only", "allow")
	out.Remote = strings.TrimSpace(out.Remote)
	if out.Remote == "" {
		out.Remote = "origin"
	}
	out.SyncStrategy = normalizePolicy(out.SyncStrategy, "merge", "merge", "rebase")
	out.FinishMode = normalizePolicy(out.FinishMode, "local-merge", "local-merge", "pr", "manual")
	out.MergeStrategy = normalizePolicy(out.MergeStrategy, "no-ff", "no-ff", "ff-only", "squash")
	out.CommitArtifacts = normalizePolicy(out.CommitArtifacts, "local-only", "local-only", "always", "never")
	out.MergeMessageTemplate = strings.TrimSpace(out.MergeMessageTemplate)
	out.ArtifactsCommitMessage = strings.TrimSpace(out.ArtifactsCommitMessage)
	out.RulesNote = strings.TrimSpace(out.RulesNote)
	if out.PR != nil {
		pr := *out.PR
		pr.Provider = normalizePolicy(pr.Provider, "auto", "auto", "github", "gitlab")
		pr.TitleTemplate = strings.TrimSpace(pr.TitleTemplate)
		out.PR = &pr
	}
	return out
}

// MergeGitConfig merges an optional service-level override on top of a workspace-level base.
func MergeGitConfig(base, override *GitConfig) GitConfig {
	var merged GitConfig
	for _, layer := range []*GitConfig{base, override} {
		if layer == nil {
			continue
		}
		// Keep explicit false values and distinguish missing fields from defaults.
		data := layer.raw
		if data == nil {
			data, _ = json.Marshal(layer)
		}
		if layer.Branches != nil {
			merged.Branches = nil
			if layer.DefaultType() != "" {
				merged.BranchTemplate = ""
			}
		}
		if layer.BranchTemplate != "" {
			merged.Branches = nil
		}
		_ = json.Unmarshal(data, &merged)
	}
	return merged.Normalized()
}

func (g GitConfig) FetchEnabled() bool           { return g.FetchBeforeBranch == nil || *g.FetchBeforeBranch }
func (g GitConfig) WarnBaseOverlapEnabled() bool { return g.WarnBaseOverlap == nil || *g.WarnBaseOverlap }

// Validate validates GitConfig enum values, remote name, and regex patterns.
func (g GitConfig) Validate() error {
	return g.validate()
}

func (g GitConfig) validate() error {
	n := g.Normalized()
	checks := []struct {
		field   string
		raw     string
		norm    string
		allowed string
	}{
		{"sync_strategy", g.SyncStrategy, n.SyncStrategy, "merge, rebase"},
		{"push_policy", g.PushPolicy, n.PushPolicy, "deny, feature-only, allow"},
		{"finish_mode", g.FinishMode, n.FinishMode, "local-merge, pr, manual"},
		{"merge_strategy", g.MergeStrategy, n.MergeStrategy, "no-ff, ff-only, squash"},
		{"commit_artifacts", g.CommitArtifacts, n.CommitArtifacts, "local-only, always, never"},
		{"commit_preset", g.CommitPreset, n.CommitPreset, "conventional"},
		{"pr.provider", g.provider(), n.provider(), "auto, github, gitlab"},
	}
	for _, c := range checks {
		if c.raw != "" && c.raw != c.norm {
			return fmt.Errorf("неизвестное значение git.%s: %q (допустимо: %s)", c.field, c.raw, c.allowed)
		}
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]*$`).MatchString(n.Remote) {
		return fmt.Errorf("некорректный git.remote %q", n.Remote)
	}
	for _, pat := range []string{g.TicketPattern, g.BranchPattern, g.CommitPattern} {
		if _, err := regexp.Compile(strings.ReplaceAll(pat, "{ticket}", "ID")); err != nil {
			return err
		}
	}
	return g.validateBranches()
}

func (g GitConfig) provider() string {
	if g.PR == nil {
		return ""
	}
	return g.PR.Provider
}

// EffectiveProtectedBranches returns default_branch + protected_branches deduplicated.
func (g GitConfig) EffectiveProtectedBranches() []string {
	norm := g.Normalized()
	seen := map[string]bool{}
	var out []string
	patterns := append([]string{norm.DefaultBranch}, norm.ProtectedBranches...)
	for _, k := range g.BranchKeys() {
		b := g.Branches[k]
		if b.IsProtected() {
			patterns = append(patterns, b.Patterns(k)...)
		} else if b.Pattern(k) == norm.DefaultBranch {
			patterns[0] = ""
		}
	}
	for _, b := range patterns {
		b = strings.TrimSpace(b)
		if b != "" && !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	return out
}

// EffectiveCommitPattern returns the active commit subject regex (custom pattern or preset).
func (g GitConfig) EffectiveCommitPattern() string {
	norm := g.Normalized()
	if norm.CommitPattern != "" {
		return norm.CommitPattern
	}
	if norm.CommitPreset == "conventional" {
		return ConventionalCommitPattern
	}
	return ""
}

// EffectivePR returns normalized PRConfig (non-nil).
func (g GitConfig) EffectivePR() PRConfig {
	norm := g.Normalized()
	if norm.PR != nil {
		return *norm.PR
	}
	return PRConfig{Provider: "auto"}
}

// ShouldCommitArtifacts reports whether docs/features/<slug>/*.md should be committed
// during finish for the given effective finish mode ("local-merge" | "pr" | "manual").
func (g GitConfig) ShouldCommitArtifacts(finishMode string) bool {
	norm := g.Normalized()
	switch norm.CommitArtifacts {
	case "always":
		return true
	case "never":
		return false
	default: // "local-only"
		return finishMode == "local-merge"
	}
}

// ExtractTicket extracts the first match of ticket_pattern from text, or "" if none.
func (g GitConfig) ExtractTicket(text string) string {
	pat := strings.TrimSpace(g.TicketPattern)
	if pat == "" || strings.TrimSpace(text) == "" {
		return ""
	}
	rx, err := regexp.Compile(pat)
	if err != nil {
		return ""
	}
	return rx.FindString(text)
}

var (
	multiDashRe   = regexp.MustCompile(`-{2,}`)
	multiSlashRe  = regexp.MustCompile(`/{2,}`)
	multiSpaceRe  = regexp.MustCompile(`\s{2,}`)
	emptyBrackRe  = regexp.MustCompile(`\[\s*\]|\(\s*\)`)
	leadingSepRe  = regexp.MustCompile(`^[-_/:\s]+`)
	trailingSepRe = regexp.MustCompile(`[-_/:\s]+$`)
)

// RenderBranchName expands branch_template using {slug} and optional {ticket}.
func (g GitConfig) RenderBranchName(slug, ticket string) string {
	norm := g.Normalized()
	tmpl := norm.BranchTemplate
	if tmpl == "" {
		tmpl = norm.Branches[norm.DefaultType()].Branch
		if tmpl == "" {
			tmpl = "feature/{slug}"
		}
	}
	t := strings.TrimSpace(ticket)
	out := strings.ReplaceAll(tmpl, "{slug}", slug)
	if t != "" {
		out = strings.ReplaceAll(out, "{ticket}", t)
	} else {
		// Remove {ticket} and clean up dangling separators like "feature/-slug" or "/slug".
		out = strings.ReplaceAll(out, "{ticket}-", "")
		out = strings.ReplaceAll(out, "-{ticket}", "")
		out = strings.ReplaceAll(out, "{ticket}_", "")
		out = strings.ReplaceAll(out, "_{ticket}", "")
		out = strings.ReplaceAll(out, "{ticket}/", "")
		out = strings.ReplaceAll(out, "/{ticket}", "")
		out = strings.ReplaceAll(out, "{ticket}", "")
	}
	out = multiSlashRe.ReplaceAllString(out, "/")
	out = multiDashRe.ReplaceAllString(out, "-")
	out = strings.ReplaceAll(out, "/-", "/")
	out = strings.ReplaceAll(out, "-/", "/")
	out = strings.Trim(out, "/-_")
	if out == "" {
		return "feature/" + slug
	}
	return out
}

// RenderMessageTemplate expands placeholders ({slug}, {ticket}, {branch}, {default_branch}, {title})
// and strips empty brackets/extra whitespace when {ticket} is omitted.
func RenderMessageTemplate(tmpl string, vars map[string]string) string {
	out := tmpl
	ticket := strings.TrimSpace(vars["ticket"])
	if ticket == "" {
		out = strings.ReplaceAll(out, "[{ticket}] ", "")
		out = strings.ReplaceAll(out, " [{ticket}]", "")
		out = strings.ReplaceAll(out, "[{ticket}]", "")
		out = strings.ReplaceAll(out, "({ticket}) ", "")
		out = strings.ReplaceAll(out, " ({ticket})", "")
		out = strings.ReplaceAll(out, "({ticket})", "")
		out = strings.ReplaceAll(out, "{ticket}: ", "")
		out = strings.ReplaceAll(out, "{ticket} - ", "")
		out = strings.ReplaceAll(out, "{ticket} ", "")
		out = strings.ReplaceAll(out, " {ticket}", "")
		out = strings.ReplaceAll(out, "{ticket}", "")
	}
	var replacements []string
	for _, key := range []string{"slug", "ticket", "branch", "default_branch", "target_branch", "title"} {
		if value, ok := vars[key]; ok {
			replacements = append(replacements, "{"+key+"}", strings.TrimSpace(value))
		}
	}
	out = strings.NewReplacer(replacements...).Replace(out)
	out = emptyBrackRe.ReplaceAllString(out, "")
	out = multiSpaceRe.ReplaceAllString(out, " ")
	out = strings.TrimSpace(out)
	out = leadingSepRe.ReplaceAllString(out, "")
	out = trailingSepRe.ReplaceAllString(out, "")
	return strings.TrimSpace(out)
}

// ConfigSchema returns a structured machine- and human-readable reference of
// all supported .yah.json fields, defaults, and allowed enum values.
func ConfigSchema() map[string]any {
	return map[string]any{
		"config_files":    []string{".yah.json", "docs/agent-workflow/config.json"},
		"multi_repo_note": "Единый источник правды для default_branch и git-политики — .yah.json (в single-repo и в корне multi-repo; сервис наследует git.default_branch из корневого .yah.json и может переопределить его в своём <service>/.yah.json). Поле default_branch в workspace.json остаётся только как legacy-фолбэк.",
		"fields": map[string]any{
			"config_version": map[string]any{
				"type":        "int",
				"default":     0,
				"current":     CurrentConfigVersion,
				"description": "Версия схемы конфигурации yah (0/отсутствует — legacy; актуальная версия: 1).",
			},
			"embedded_docs": map[string]any{"type": "boolean", "default": false, "description": "Использовать встроенные инструкции без копирования в проект."},
			"runtime": map[string]any{
				"type":    "string",
				"default": "auto",
				"enum":    []string{"auto", "orca", "opencode", "codex", "claude", "manual"},
			},
			"packs": map[string]any{
				"type":        "string[]",
				"default":     []string{"auto"},
				"builtin":     append([]string(nil), BuiltinPacks...),
				"special":     []string{"auto", "[] (disable auto-detection)"},
				"custom_path": "docs/agent-workflow/packs/<name>.md",
			},
			"routine_checks": map[string]any{
				"type":        "string[]",
				"default":     []string{},
				"description": "Быстрые детерминированные команды проверки (typecheck, lint, быстрые unit-тесты).",
			},
			"timeout_seconds": map[string]any{
				"type":    "int",
				"default": 120,
			},
			"preview_command": map[string]any{
				"type":        "string",
				"description": "Команда запуска локального превью для FLOW preview (поддерживает {port}).",
			},
			"preview_url": map[string]any{
				"type":        "string",
				"default":     "http://127.0.0.1:{port}",
				"description": "URL превью (поддерживает {port}).",
			},
			"preview_ready_timeout": map[string]any{
				"type":    "int",
				"default": 30,
			},
			"fresh_builder_on_fix": map[string]any{
				"type":    "string",
				"default": "auto",
				"enum":    []string{"auto", "always", "never"},
			},
			"fs_observation": map[string]any{
				"type":    "string",
				"default": "workspace",
				"enum":    []string{"workspace", "always", "off"},
			},
			"runtime_models": map[string]any{
				"type":        "map<role, string | {model, effort?}>",
				"roles":       []string{"researcher", "planner", "planner_quick", "builder", "reviewer"},
				"description": "Переопределение моделей (и опционального effort) для CLI-рантаймов (opencode, codex, claude). Опциональный ключ planner_quick используется при запуске `yah role planner <slug> --quick` с фолбэком на planner.",
			},
			"role_models": map[string]any{
				"type":        "map<role, {agent, model, effort?}[]>",
				"roles":       []string{"researcher", "planner", "planner_quick", "builder", "reviewer"},
				"description": "Приоритет моделей и квотный фолбэк для Orca (см. yah info models --runtime orca). Опциональный ключ planner_quick используется при запуске `yah role planner <slug> --quick` с фолбэком на planner.",
			},
			"council": map[string]any{
				"members": map[string]any{
					"type":        "{agent, model?, effort?, lens?, name?}[]",
					"agent_enum":  []string{"claude", "codex", "antigravity", "opencode", "manual"},
					"lens_enum":   []string{"critic", "minimalist", "architect"},
					"description": "Участники независимого консилиума `yah council` (если не задано — автодетект до 3 разных агентов в PATH).",
				},
				"timeout_seconds": map[string]any{
					"type":    "int",
					"default": 180,
				},
			},
			"auto": map[string]any{
				"stop_at": map[string]any{
					"type":        "string",
					"default":     "accepted",
					"enum":        []string{"accepted", "draft-pr", "finish", "off"},
					"description": "Целевая остановка Delivery Autopilot (off запрещает автопилот и не перекрывается --until).",
				},
				"max_wall_time": map[string]any{
					"type":        "string (Go duration)",
					"default":     "30m",
					"description": "Максимальное общее время работы автопилота.",
				},
				"step_timeout": map[string]any{
					"type":        "string (Go duration)",
					"default":     "15m",
					"description": "Максимальное время одного шага роли (Builder/Reviewer).",
				},
				"max_diff_files": map[string]any{
					"type":        "int",
					"default":     0,
					"description": "Максимум изменённых файлов в BASE..END до запуска Reviewer (0 = без ограничения).",
				},
				"escalate_paths": map[string]any{
					"type":        "string[]",
					"default":     []string{},
					"description": "Glob-паттерны путей (поддерживается **), при изменении которых автопилот паузится на accepted.",
				},
			},
			"git": map[string]any{
				"default_branch": map[string]any{
					"type":        "string",
					"default":     "main",
					"description": "Основная ветка интеграции (единый источник правды в .yah.json как для single-repo, так и для multi-repo; сервис наследует значение корня и при отличии переопределяет в своём .yah.json).",
				},
				"protected_branches": map[string]any{
					"type":        "string[]",
					"default":     []string{},
					"description": "Дополнительные защищённые ветки/глобы (например, release/*, develop).",
				},
				"remote": map[string]any{
					"type":    "string",
					"default": "origin",
				},
				"fetch_before_branch": map[string]any{
					"type":    "bool",
					"default": true,
				},
				"warn_base_overlap": map[string]any{
					"type":        "bool",
					"default":     true,
					"description": "Предупреждать о пересечении изменённых файлов с новыми коммитами в базовой/целевой ветке (локально, без git fetch).",
				},
				"branches": map[string]any{"type": "map[string]object", "description": "Ключ = --type. branch по умолчанию равен ключу. Задача: into, branch с {slug} и необязательным {ticket}, default, backport[], branch_pattern. Проект: имя или glob (* ?), from, merge_to[], tags. protected по умолчанию true для проекта, false для задачи. push: allow или deny."},
				"branch_template": map[string]any{
					"type":    "string",
					"default": "feature/{slug}",
				},
				"branch_pattern": map[string]any{
					"type":        "string (Go regexp)",
					"description": "Обязательный regex имени ветки (поддерживает {ticket}).",
				},
				"ticket_pattern": map[string]any{
					"type":        "string (Go regexp)",
					"description": "Формат ID задачи, например [A-Z]+-[0-9]+.",
				},
				"require_ticket_in_branch": map[string]any{
					"type":    "bool",
					"default": false,
				},
				"require_ticket_in_commit": map[string]any{
					"type":    "bool",
					"default": false,
				},
				"commit_preset": map[string]any{
					"type":    "string",
					"default": "",
					"enum":    []string{"", "conventional"},
				},
				"commit_pattern": map[string]any{
					"type":        "string (Go regexp)",
					"description": "Свой regex заголовка коммита (имеет приоритет над commit_preset).",
				},
				"commit_example": map[string]any{
					"type": "string",
				},
				"push_policy": map[string]any{
					"type":    "string",
					"default": "deny",
					"enum":    []string{"deny", "feature-only", "allow"},
				},
				"sync_strategy": map[string]any{
					"type":    "string",
					"default": "merge",
					"enum":    []string{"merge", "rebase"},
				},
				"finish_mode": map[string]any{
					"type":    "string",
					"default": "local-merge",
					"enum":    []string{"local-merge", "pr", "manual"},
				},
				"merge_strategy": map[string]any{
					"type":    "string",
					"default": "no-ff",
					"enum":    []string{"no-ff", "ff-only", "squash"},
				},
				"merge_message_template": map[string]any{
					"type":    "string",
					"default": "Merge {slug} into {default_branch}",
				},
				"artifacts_commit_message": map[string]any{
					"type":    "string",
					"default": "Record {slug} feature artifacts",
				},
				"commit_artifacts": map[string]any{
					"type":    "string",
					"default": "local-only",
					"enum":    []string{"local-only", "always", "never"},
				},
				"rules_note": map[string]any{
					"type": "string",
				},
				"pr": map[string]any{
					"connector":      map[string]any{"type": "string", "description": "Имя внешнего коннектора (обязателен при finish_mode=pr)."},
					"provider":       map[string]any{"type": "string", "default": "auto", "enum": []string{"auto", "github", "gitlab"}},
					"draft":          map[string]any{"type": "bool", "default": false},
					"title_template": map[string]any{"type": "string", "default": "[{ticket}] {title}"},
					"labels":         map[string]any{"type": "string[]"},
					"reviewers":      map[string]any{"type": "string[]"},
					"squash":         map[string]any{"type": "bool", "default": false},
					"delete_branch":  map[string]any{"type": "bool", "default": false},
					"auto_merge":     map[string]any{"type": "bool", "default": false},
				},
			},
			"hooks": map[string]any{
				"type": "map<event, {matcher?, command, timeout?, on_error?}[]>",
				"events": []string{
					"before_transition",
					"validate_done",
					"after_transition",
					"prepare_dispatch",
					"prompt_dynamic",
					"before_finish",
					"after_finish",
					"after_cleanup",
				},
				"on_error_enum": []string{"fail", "warn"},
			},
		},
	}
}

// ValidRole reports whether role is one of the 4 built-in workflow roles.
func ValidRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "researcher", "planner", "builder", "reviewer":
		return true
	}
	return false
}

// DefaultGateConfig returns the default harness configuration.
func DefaultGateConfig() GateConfig {
	return GateConfig{
		TimeoutSeconds:      120,
		PreviewURL:          "http://127.0.0.1:{port}",
		PreviewReadyTimeout: 30,
		FreshBuilderOnFix:   "auto",
		FSObservation:       "workspace",
		Runtime:             "auto",
	}
}

// LoadGateConfig reads .yah.json or docs/agent-workflow/config.json if present.
func LoadGateConfig(root string) (GateConfig, error) {
	cfg := DefaultGateConfig()
	for _, rel := range []string{".yah.json", filepath.Join("docs", "agent-workflow", "config.json")} {
		p := filepath.Join(root, rel)
		info, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return cfg, err
		}
		if info.IsDir() {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return cfg, err
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			return cfg, fmt.Errorf("Неверный формат %s: ожидается JSON-объект (%w).", rel, err)
		}
		if raw == nil {
			return cfg, fmt.Errorf("Неверный формат %s: ожидается JSON-объект.", rel)
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			return cfg, fmt.Errorf("Неверный формат %s: %w", rel, err)
		}
		if cfg.ConfigVersion < 0 {
			return cfg, fmt.Errorf("Некорректное значение config_version в %s: %d (ожидается >= 0)", rel, cfg.ConfigVersion)
		}
		if _, ok := raw["packs"]; ok {
			cfg.HasPacks = true
			normPacks, err := NormalizePacks(cfg.Packs, true)
			if err != nil {
				return cfg, fmt.Errorf("Неверный формат %s (packs): %w", rel, err)
			}
			cfg.Packs = normPacks
		}
		if _, ok := raw["routine_checks"]; ok {
			cfg.HasRoutineChecks = true
		}
		if _, ok := raw["timeout_seconds"]; ok {
			cfg.HasTimeoutSeconds = true
		}
		if cfg.TimeoutSeconds <= 0 {
			cfg.TimeoutSeconds = 120
		}
		if strings.TrimSpace(cfg.PreviewURL) == "" {
			cfg.PreviewURL = "http://127.0.0.1:{port}"
		}
		if cfg.PreviewReadyTimeout <= 0 {
			cfg.PreviewReadyTimeout = 30
		}
		cfg.FreshBuilderOnFix = normalizePolicy(cfg.FreshBuilderOnFix, "auto", "auto", "always", "never")
		cfg.FSObservation = normalizePolicy(cfg.FSObservation, "workspace", "workspace", "always", "off")
		if cfg.Git != nil {
			cfg.Git.raw = raw["git"]
			if err := cfg.Git.validate(); err != nil {
				return cfg, err
			}
		}
		if cfg.Council != nil {
			if err := cfg.Council.Validate(); err != nil {
				return cfg, err
			}
		}
		for roleName, rm := range cfg.RuntimeModels {
			if err := rm.Validate(); err != nil {
				return cfg, fmt.Errorf("runtime_models.%s: %w", roleName, err)
			}
		}
		for roleName, list := range cfg.RoleModels {
			for i, entry := range list {
				if err := entry.Validate(); err != nil {
					return cfg, fmt.Errorf("role_models.%s[%d]: %w", roleName, i, err)
				}
			}
		}
		if cfg.Auto != nil {
			if err := cfg.Auto.Validate(); err != nil {
				return cfg, err
			}
		}
		return cfg, nil
	}
	return cfg, nil
}

func normalizePolicy(val, def string, allowed ...string) string {
	v := strings.ToLower(strings.TrimSpace(val))
	if v == "" {
		return def
	}
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	return def
}
