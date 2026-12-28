package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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

// RoleModelConfig specifies a preferred (agent, model, effort) entry for a role
// in Orca runtime (stored in .yah.json under "role_models").
type RoleModelConfig struct {
	Agent  string `json:"agent"`
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

// GateConfig represents project-level harness configuration loaded from
// .yah.json or docs/agent-workflow/config.json.
type GateConfig struct {
	RoutineChecks     []string                     `json:"routine_checks,omitempty"`
	TimeoutSeconds    int                          `json:"timeout_seconds,omitempty"`
	FreshBuilderOnFix string                       `json:"fresh_builder_on_fix,omitempty"` // "auto" | "always" | "never"
	FSObservation     string                       `json:"fs_observation,omitempty"`       // "workspace" | "always" | "off"
	Runtime           string                       `json:"runtime,omitempty"`              // "auto" | "orca" | "opencode" | "codex" | "claude" | "manual"
	RuntimeModels     map[string]string            `json:"runtime_models,omitempty"`       // optional per-role model override for CLI runtimes
	RoleModels        map[string][]RoleModelConfig `json:"role_models,omitempty"`          // optional per-role model priority override for Orca
	Git               *GitConfig                   `json:"git,omitempty"`                  // optional GitFlow, branch/commit/ticket, push & PR policy
	Hooks             map[string][]ShellHookConfig `json:"hooks,omitempty"`
	HasRoutineChecks  bool                         `json:"-"`
	HasTimeoutSeconds bool                         `json:"-"`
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
	if out.BranchTemplate == "" {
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
		_ = json.Unmarshal(data, &merged)
	}
	return merged.Normalized()
}

func (g GitConfig) FetchEnabled() bool { return g.FetchBeforeBranch == nil || *g.FetchBeforeBranch }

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
	return nil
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
	for _, b := range append([]string{norm.DefaultBranch}, norm.ProtectedBranches...) {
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
		tmpl = "feature/{slug}"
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
	for _, key := range []string{"slug", "ticket", "branch", "default_branch", "title"} {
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

// DefaultGateConfig returns the default harness configuration.
func DefaultGateConfig() GateConfig {
	return GateConfig{
		TimeoutSeconds:    120,
		FreshBuilderOnFix: "auto",
		FSObservation:     "workspace",
		Runtime:           "auto",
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
		if _, ok := raw["routine_checks"]; ok {
			cfg.HasRoutineChecks = true
		}
		if _, ok := raw["timeout_seconds"]; ok {
			cfg.HasTimeoutSeconds = true
		}
		if cfg.TimeoutSeconds <= 0 {
			cfg.TimeoutSeconds = 120
		}
		cfg.FreshBuilderOnFix = normalizePolicy(cfg.FreshBuilderOnFix, "auto", "auto", "always", "never")
		cfg.FSObservation = normalizePolicy(cfg.FSObservation, "workspace", "workspace", "always", "off")
		if cfg.Git != nil {
			cfg.Git.raw = raw["git"]
			if err := cfg.Git.validate(); err != nil {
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
