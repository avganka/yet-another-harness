package core

import (
	"fmt"
	"strings"
)

// QueryConfig resolves a single dot-separated configuration key against cfg
// with effective defaults applied.
// It returns (value, true, nil) when set or defaulted, (nil, false, nil) for
// known optional fields or absent dynamic map entries, and an error for
// malformed or unknown structural keys.
func QueryConfig(cfg GateConfig, key string) (any, bool, error) {
	parts, err := splitConfigPath(key)
	if err != nil {
		return nil, false, err
	}

	switch parts[0] {
	case "config_version":
		return queryLeaf(key, parts[1:], cfg.ConfigVersion, true)
	case "runtime":
		return queryLeaf(key, parts[1:], effectiveStr(cfg.Runtime, "auto"), true)
	case "packs":
		if !cfg.HasPacks {
			return queryLeaf(key, parts[1:], []string{"auto"}, true)
		}
		return queryLeaf(key, parts[1:], nonNilStrings(cfg.Packs), true)
	case "routine_checks":
		return queryLeaf(key, parts[1:], nonNilStrings(cfg.RoutineChecks), true)
	case "timeout_seconds":
		v := cfg.TimeoutSeconds
		if v <= 0 {
			v = 120
		}
		return queryLeaf(key, parts[1:], v, true)
	case "preview_command":
		return queryOptStr(key, parts[1:], cfg.PreviewCommand)
	case "preview_url":
		return queryLeaf(key, parts[1:], effectiveStr(cfg.PreviewURL, "http://127.0.0.1:{port}"), true)
	case "preview_ready_timeout":
		v := cfg.PreviewReadyTimeout
		if v <= 0 {
			v = 30
		}
		return queryLeaf(key, parts[1:], v, true)
	case "fresh_builder_on_fix":
		return queryLeaf(key, parts[1:], effectiveStr(cfg.FreshBuilderOnFix, "auto"), true)
	case "fs_observation":
		return queryLeaf(key, parts[1:], effectiveStr(cfg.FSObservation, "workspace"), true)
	case "runtime_models":
		return queryRuntimeModels(key, parts[1:], cfg.RuntimeModels)
	case "role_models":
		return querySliceMap(key, parts[1:], cfg.RoleModels)
	case "hooks":
		return querySliceMap(key, parts[1:], cfg.Hooks)
	case "council":
		return queryCouncil(cfg.Council, key, parts[1:])
	case "auto":
		return queryAuto(cfg.EffectiveAuto(), key, parts[1:])
	case "git":
		return queryGit(cfg.EffectiveGit(), key, parts[1:])
	default:
		return nil, false, unknownKeyErr(key)
	}
}

// QueryConfigSchema returns the full ConfigSchema() when no keys are given,
// the schema node for a single key, or a map of key -> schema node for
// multiple keys. It returns an error for malformed keys, unknown paths, or
// attempts to descend below a leaf descriptor (a map containing "type").
func QueryConfigSchema(keys ...string) (any, error) {
	schema := ConfigSchema()
	if len(keys) == 0 {
		return schema, nil
	}
	fields, _ := schema["fields"].(map[string]any)
	if len(keys) == 1 {
		return lookupSchemaNode(fields, keys[0])
	}
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		node, err := lookupSchemaNode(fields, k)
		if err != nil {
			return nil, err
		}
		out[k] = node
	}
	return out, nil
}

func lookupSchemaNode(fields map[string]any, key string) (any, error) {
	parts, err := splitConfigPath(key)
	if err != nil {
		return nil, err
	}
	var cur any = fields
	for i, seg := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, unknownKeyErr(key)
		}
		// Leaf field descriptors in ConfigSchema() always declare "type".
		if i > 0 {
			if _, isLeaf := m["type"]; isLeaf {
				return nil, fmt.Errorf("ключ схемы %q является листовым полем; вложенный путь %q недопустим", strings.Join(parts[:i], "."), key)
			}
		}
		next, exists := m[seg]
		if !exists {
			return nil, unknownKeyErr(key)
		}
		cur = next
	}
	return cur, nil
}

func splitConfigPath(key string) ([]string, error) {
	if key == "" || strings.HasPrefix(key, ".") || strings.HasSuffix(key, ".") || strings.Contains(key, "..") {
		return nil, fmt.Errorf("некорректный ключ конфигурации: %q", key)
	}
	parts := strings.Split(key, ".")
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			return nil, fmt.Errorf("некорректный ключ конфигурации: %q", key)
		}
	}
	return parts, nil
}

func unknownKeyErr(key string) error {
	return fmt.Errorf("неизвестный ключ конфигурации: %q", key)
}

func effectiveStr(v, def string) string {
	if s := strings.TrimSpace(v); s != "" {
		return s
	}
	return def
}

func nonNilStrings(s []string) []string {
	if len(s) == 0 {
		return []string{}
	}
	return s
}

func queryLeaf(key string, rest []string, val any, set bool) (any, bool, error) {
	if len(rest) > 0 {
		return nil, false, unknownKeyErr(key)
	}
	return val, set, nil
}

func queryOptStr(key string, rest []string, v string) (any, bool, error) {
	if len(rest) > 0 {
		return nil, false, unknownKeyErr(key)
	}
	if strings.TrimSpace(v) == "" {
		return nil, false, nil
	}
	return v, true, nil
}

func queryOptStrings(key string, rest []string, v []string) (any, bool, error) {
	if len(rest) > 0 {
		return nil, false, unknownKeyErr(key)
	}
	if len(v) == 0 {
		return nil, false, nil
	}
	return v, true, nil
}

func queryRuntimeModels(key string, rest []string, m map[string]RuntimeModelConfig) (any, bool, error) {
	switch len(rest) {
	case 0:
		if len(m) == 0 {
			return nil, false, nil
		}
		return m, true, nil
	case 1:
		rm, ok := m[rest[0]]
		if !ok {
			return nil, false, nil
		}
		if strings.TrimSpace(rm.Effort) == "" {
			return rm.Model, true, nil
		}
		return rm, true, nil
	case 2:
		switch rest[1] {
		case "model", "effort":
		default:
			return nil, false, unknownKeyErr(key)
		}
		rm, ok := m[rest[0]]
		if !ok {
			return nil, false, nil
		}
		switch rest[1] {
		case "model":
			return rm.Model, true, nil
		case "effort":
			if strings.TrimSpace(rm.Effort) == "" {
				return nil, false, nil
			}
			return rm.Effort, true, nil
		}
		return nil, false, unknownKeyErr(key)
	default:
		return nil, false, unknownKeyErr(key)
	}
}

func querySliceMap[T any](key string, rest []string, m map[string][]T) (any, bool, error) {
	switch len(rest) {
	case 0:
		if len(m) == 0 {
			return nil, false, nil
		}
		return m, true, nil
	case 1:
		v, ok := m[rest[0]]
		if !ok {
			return nil, false, nil
		}
		return v, true, nil
	default:
		return nil, false, unknownKeyErr(key)
	}
}

func queryCouncil(c *CouncilConfig, key string, rest []string) (any, bool, error) {
	eff := CouncilConfig{TimeoutSeconds: 180}
	if c != nil {
		eff = *c
		if eff.TimeoutSeconds <= 0 {
			eff.TimeoutSeconds = 180
		}
	}
	if len(rest) == 0 {
		return eff, true, nil
	}
	if len(rest) > 1 {
		return nil, false, unknownKeyErr(key)
	}
	switch rest[0] {
	case "members":
		if len(eff.Members) == 0 {
			return nil, false, nil
		}
		return eff.Members, true, nil
	case "timeout_seconds":
		return eff.TimeoutSeconds, true, nil
	default:
		return nil, false, unknownKeyErr(key)
	}
}

func queryAuto(a AutoConfig, key string, rest []string) (any, bool, error) {
	if len(rest) == 0 {
		return a, true, nil
	}
	if len(rest) > 1 {
		return nil, false, unknownKeyErr(key)
	}
	switch rest[0] {
	case "stop_at":
		return a.StopAt, true, nil
	case "max_wall_time":
		return a.MaxWallTime, true, nil
	case "step_timeout":
		return a.StepTimeout, true, nil
	case "max_diff_files":
		return a.MaxDiffFiles, true, nil
	case "escalate_paths":
		return nonNilStrings(a.EscalatePaths), true, nil
	default:
		return nil, false, unknownKeyErr(key)
	}
}

func queryGit(g GitConfig, key string, rest []string) (any, bool, error) {
	if len(rest) == 0 {
		return g, true, nil
	}
	switch rest[0] {
	case "default_branch":
		return queryLeaf(key, rest[1:], g.DefaultBranch, true)
	case "protected_branches":
		return queryLeaf(key, rest[1:], nonNilStrings(g.ProtectedBranches), true)
	case "remote":
		return queryLeaf(key, rest[1:], g.Remote, true)
	case "fetch_before_branch":
		return queryLeaf(key, rest[1:], g.FetchEnabled(), true)
	case "warn_base_overlap":
		return queryLeaf(key, rest[1:], g.WarnBaseOverlapEnabled(), true)
	case "branches":
		return queryGitBranches(g.Branches, key, rest[1:])
	case "branch_template":
		return queryOptStr(key, rest[1:], g.BranchTemplate)
	case "branch_pattern":
		return queryOptStr(key, rest[1:], g.BranchPattern)
	case "ticket_pattern":
		return queryOptStr(key, rest[1:], g.TicketPattern)
	case "require_ticket_in_branch":
		return queryLeaf(key, rest[1:], g.RequireTicketInBranch, true)
	case "require_ticket_in_commit":
		return queryLeaf(key, rest[1:], g.RequireTicketInCommit, true)
	case "commit_preset":
		return queryLeaf(key, rest[1:], g.CommitPreset, true)
	case "commit_pattern":
		return queryOptStr(key, rest[1:], g.CommitPattern)
	case "commit_example":
		return queryOptStr(key, rest[1:], g.CommitExample)
	case "push_policy":
		return queryLeaf(key, rest[1:], g.PushPolicy, true)
	case "sync_strategy":
		return queryLeaf(key, rest[1:], g.SyncStrategy, true)
	case "finish_mode":
		return queryLeaf(key, rest[1:], g.FinishMode, true)
	case "merge_strategy":
		return queryLeaf(key, rest[1:], g.MergeStrategy, true)
	case "merge_message_template":
		return queryLeaf(key, rest[1:], effectiveStr(g.MergeMessageTemplate, "Merge {slug} into {default_branch}"), true)
	case "artifacts_commit_message":
		return queryLeaf(key, rest[1:], effectiveStr(g.ArtifactsCommitMessage, "Record {slug} feature artifacts"), true)
	case "commit_artifacts":
		return queryLeaf(key, rest[1:], g.CommitArtifacts, true)
	case "rules_note":
		return queryOptStr(key, rest[1:], g.RulesNote)
	case "pr":
		return queryGitPR(g.EffectivePR(), key, rest[1:])
	default:
		return nil, false, unknownKeyErr(key)
	}
}

func queryGitPR(pr PRConfig, key string, rest []string) (any, bool, error) {
	if len(rest) == 0 {
		return pr, true, nil
	}
	if len(rest) > 1 {
		return nil, false, unknownKeyErr(key)
	}
	switch rest[0] {
	case "connector":
		return optStrVal(pr.Connector)
	case "provider":
		return effectiveStr(pr.Provider, "auto"), true, nil
	case "draft":
		return pr.Draft, true, nil
	case "title_template":
		return effectiveStr(pr.TitleTemplate, "[{ticket}] {title}"), true, nil
	case "labels":
		return queryOptStrings(key, nil, pr.Labels)
	case "reviewers":
		return queryOptStrings(key, nil, pr.Reviewers)
	case "squash":
		return pr.Squash, true, nil
	case "delete_branch":
		return pr.DeleteBranch, true, nil
	case "auto_merge":
		return pr.AutoMerge, true, nil
	default:
		return nil, false, unknownKeyErr(key)
	}
}

func queryGitBranches(branches map[string]BranchConfig, key string, rest []string) (any, bool, error) {
	switch len(rest) {
	case 0:
		if len(branches) == 0 {
			return nil, false, nil
		}
		return branches, true, nil
	case 1:
		b, ok := branches[rest[0]]
		if !ok {
			return nil, false, nil
		}
		return b, true, nil
	case 2:
		role, field := rest[0], rest[1]
		b, ok := branches[role]
		switch field {
		case "branch", "into", "from", "merge_to", "backport", "tags", "push", "default", "protected", "branch_pattern":
		default:
			return nil, false, unknownKeyErr(key)
		}
		if !ok {
			return nil, false, nil
		}
		switch field {
		case "branch":
			return b.Name(role), true, nil
		case "into":
			return optStrVal(b.Into)
		case "from":
			return optStrVal(b.From)
		case "merge_to":
			return queryOptStrings(key, nil, b.MergeTo)
		case "backport":
			return queryOptStrings(key, nil, b.Backport)
		case "tags":
			return optStrVal(b.Tags)
		case "push":
			return optStrVal(b.Push)
		case "default":
			return b.Default, true, nil
		case "protected":
			return b.IsProtected(), true, nil
		case "branch_pattern":
			return optStrVal(b.BranchPattern)
		}
	}
	return nil, false, unknownKeyErr(key)
}

func optStrVal(v string) (any, bool, error) {
	if strings.TrimSpace(v) == "" {
		return nil, false, nil
	}
	return v, true, nil
}
