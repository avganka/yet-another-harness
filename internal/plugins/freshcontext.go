package plugins

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"yah/internal/core"
)

// FreshContextPlugin implements clean-session handoff for Builder on FLOW fix rounds:
// - Policy fresh_builder_on_fix: "auto" (default: fixes >= 2), "always", "never"
// - Overridable per invocation via --fresh or --reuse (ev.FreshMode)
// - On fresh Builder prompts, injects a compact handoff packet (review.md + git diff --stat + spec pointer)
//   into PromptDynamic while keeping PromptStatic 100% cache-warm!
type FreshContextPlugin struct{}

func NewFreshContextPlugin() *FreshContextPlugin { return &FreshContextPlugin{} }
func (p *FreshContextPlugin) Name() string       { return "freshcontext" }

func (p *FreshContextPlugin) Apply(ctx *core.Context) error {
	ctx.Hooks.OnPrepareDispatch(40, p.decideFreshMode)
	ctx.Hooks.OnPromptDynamic(50, p.addFreshHandoff)
	return nil
}

// ShouldUseFreshBuilder determines whether a Builder fix dispatch should start a clean session.
func ShouldUseFreshBuilder(policy, override string, fixes int) bool {
	switch strings.ToLower(strings.TrimSpace(override)) {
	case "fresh":
		return true
	case "reuse":
		return false
	}
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "always":
		return true
	case "never":
		return false
	default: // "auto"
		return fixes >= 2
	}
}

func (p *FreshContextPlugin) decideFreshMode(_ context.Context, hctx *core.Context, ev *core.TransitionEvent) error {
	if ev.Action != "fix" || ev.Role != "builder" {
		return nil
	}
	fixes := 0
	if ev.State != nil {
		fixes = ev.State.Fixes
	}
	ev.UseFreshChat = ShouldUseFreshBuilder(hctx.Config.FreshBuilderOnFix, ev.FreshMode, fixes)
	return nil
}

func (p *FreshContextPlugin) addFreshHandoff(ctx context.Context, hctx *core.Context, ev *core.PromptEvent) error {
	if ev.Role == "reviewer" && ev.Fallback {
		if pointer := buildRecoveryPointer(ctx, hctx, ev.Slug, "## Context Recovery Pointer"); pointer != "" {
			ev.AddDynamic("fresh-context-handoff", 50, pointer)
		}
		return nil
	}
	if ev.Role != "builder" || (!ev.Fresh && !ev.Fallback) {
		return nil
	}

	folder := filepath.Join(hctx.Root, "docs", "features", ev.Slug)
	var b strings.Builder
	if ev.Fresh {
		b.WriteString("## Fresh-context handoff (чистая сессия на раунде исправлений)\n")
		b.WriteString(fmt.Sprintf("Предыдущий чат Builder заархивирован для сохранения чистого контекста. Прочитай `docs/features/%s/spec.md` и `docs/features/%s/implementation.md` перед правками.\n", ev.Slug, ev.Slug))
	} else {
		b.WriteString("## Fallback handoff (новая сессия после переключения модели)\n")
		b.WriteString(fmt.Sprintf("Предыдущая сессия Builder переключена на резервную модель (fallback). Прочитай `docs/features/%s/spec.md` и `docs/features/%s/implementation.md` перед правками.\n", ev.Slug, ev.Slug))
	}

	// Include compact git diff --stat across affected repos.
	if hctx.Git != nil {
		targets := hctx.Scope.Targets(ev.State, nil, "", "")
		if !hctx.Scope.IsWorkspace() && ev.State != nil && ev.State.End != "" {
			baseSHA, err := core.Field(filepath.Join(folder, "implementation.md"), "Базовый SHA всей фичи")
			if err == nil && baseSHA != "" {
				targets = hctx.Scope.Targets(ev.State, nil, baseSHA, ev.State.End)
			}
		}
		for _, t := range targets {
			if t.BaseSHA == "" || t.EndSHA == "" {
				continue
			}
			statOut, err := hctx.Git.Run(ctx, t.Path, "diff", "--stat", t.BaseSHA+".."+t.EndSHA)
			if err == nil && statOut != "" {
				b.WriteString(fmt.Sprintf("\n### Изменения в `%s` (%s..%s)\n```\n%s\n```\n", t.Name, shortSHA(t.BaseSHA), shortSHA(t.EndSHA), statOut))
			}
		}
	}

	// Include current review.md so Builder has every finding immediately.
	if reviewBytes, err := os.ReadFile(filepath.Join(folder, "review.md")); err == nil {
		reviewText := strings.TrimSpace(string(reviewBytes))
		if reviewText != "" {
			b.WriteString("\n### Актуальный review.md\n" + reviewText + "\n")
		}
	}

	if pointer := buildRecoveryPointer(ctx, hctx, ev.Slug, "### Context Recovery Pointer"); pointer != "" {
		b.WriteString("\n" + pointer)
	}

	ev.AddDynamic("fresh-context-handoff", 50, b.String())
	return nil
}

const maxRecoveryItemsPerCategory = 10

type recoveryPromptEntry struct {
	name  string
	path  string
	role  string
	round int
	info  os.FileInfo
}

type recoveryLogEntry struct {
	name string
	path string
	info os.FileInfo
}

func buildRecoveryPointer(ctx context.Context, hctx *core.Context, slug, heading string) string {
	var artifacts []string
	featureDir := filepath.Join(hctx.Root, "docs", "features", slug)
	if dirEntries, err := os.ReadDir(featureDir); err == nil {
		var names []string
		for _, de := range dirEntries {
			if strings.HasSuffix(de.Name(), ".md") {
				names = append(names, de.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			diskPath := filepath.Join(featureDir, name)
			if info, ok := statRegularFile(diskPath); ok {
				rel := filepath.ToSlash(filepath.Join("docs", "features", slug, name))
				artifacts = append(artifacts, formatRecoveryLine(rel, diskPath, info))
			}
		}
	}

	var prompts []recoveryPromptEntry
	var logs []recoveryLogEntry
	if hctx.Git != nil {
		if gitDir, err := hctx.Git.Run(ctx, hctx.Root, "rev-parse", "--absolute-git-dir"); err == nil && gitDir != "" {
			if dirEntries, err := os.ReadDir(gitDir); err == nil {
				for _, de := range dirEntries {
					name := de.Name()
					if isExcludedRecoveryFile(name, slug) {
						continue
					}
					fullPath := filepath.Join(gitDir, name)
					info, ok := statRegularFile(fullPath)
					if !ok {
						continue
					}
					if roleName, round, isPrompt := parsePromptFileName(name, slug); isPrompt {
						prompts = append(prompts, recoveryPromptEntry{
							name:  name,
							path:  fullPath,
							role:  roleName,
							round: round,
							info:  info,
						})
					} else if isFeatureLogFile(name, slug) {
						logs = append(logs, recoveryLogEntry{
							name: name,
							path: fullPath,
							info: info,
						})
					}
				}
			}
		}
	}

	sort.Slice(prompts, func(i, j int) bool {
		if prompts[i].role != prompts[j].role {
			return prompts[i].role < prompts[j].role
		}
		if prompts[i].round != prompts[j].round {
			return prompts[i].round < prompts[j].round
		}
		return prompts[i].name < prompts[j].name
	})
	hiddenPrompts := 0
	if len(prompts) > maxRecoveryItemsPerCategory {
		hiddenPrompts = len(prompts) - maxRecoveryItemsPerCategory
		prompts = prompts[hiddenPrompts:]
	}

	sort.Slice(logs, func(i, j int) bool {
		ti, tj := logs[i].info.ModTime(), logs[j].info.ModTime()
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return logs[i].name < logs[j].name
	})
	hiddenLogs := 0
	if len(logs) > maxRecoveryItemsPerCategory {
		hiddenLogs = len(logs) - maxRecoveryItemsPerCategory
		logs = logs[hiddenLogs:]
	}

	if len(artifacts) == 0 && len(prompts) == 0 && len(logs) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString(heading + "\n")
	b.WriteString("Не перечитывай перечисленные файлы целиком заранее — обращайся к нужным путям и диапазонам строк точечно только при нехватке конкретной verbatim-детали вместо угадывания.\n")
	if len(artifacts) > 0 {
		b.WriteString("\nАртефакты фичи:\n")
		for _, line := range artifacts {
			b.WriteString(line)
		}
	}
	if len(prompts) > 0 {
		b.WriteString("\nПромпты прошлых раундов:\n")
		if hiddenPrompts > 0 {
			b.WriteString(fmt.Sprintf("- ... скрыто %d более ранних файлов промптов\n", hiddenPrompts))
		}
		for _, p := range prompts {
			b.WriteString(formatRecoveryLine(p.path, p.path, p.info))
		}
	}
	if len(logs) > 0 {
		b.WriteString("\nЛоги фичи:\n")
		if hiddenLogs > 0 {
			b.WriteString(fmt.Sprintf("- ... скрыто %d более ранних файлов логов\n", hiddenLogs))
		}
		for _, l := range logs {
			b.WriteString(formatRecoveryLine(l.path, l.path, l.info))
		}
	}
	return b.String()
}

func statRegularFile(path string) (os.FileInfo, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	return info, true
}

const maxRecoveryLineCountBytes = 10 << 20 // 10 MiB

func formatRecoveryLine(displayPath, diskPath string, info os.FileInfo) string {
	if info.Size() > maxRecoveryLineCountBytes {
		return fmt.Sprintf("- `%s` (%d bytes)\n", displayPath, info.Size())
	}
	lineDesc := "0 lines"
	if f, err := os.Open(diskPath); err == nil {
		defer f.Close()
		lr := io.LimitReader(f, maxRecoveryLineCountBytes+1)
		buf := make([]byte, 32*1024)
		var lines int
		var totalRead int64
		var hasData bool
		var lastByte byte
		for {
			n, rerr := lr.Read(buf)
			if n > 0 {
				totalRead += int64(n)
				if totalRead > maxRecoveryLineCountBytes {
					return fmt.Sprintf("- `%s` (%d bytes)\n", displayPath, info.Size())
				}
				hasData = true
				lastByte = buf[n-1]
				lines += bytes.Count(buf[:n], []byte{'\n'})
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				hasData = false
				break
			}
		}
		if hasData {
			if lastByte != '\n' {
				lines++
			}
			lineDesc = fmt.Sprintf("lines 1..%d", lines)
		}
	}
	return fmt.Sprintf("- `%s` (%d bytes, %s)\n", displayPath, info.Size(), lineDesc)
}

func isExcludedRecoveryFile(name, slug string) bool {
	switch name {
	case "yah-" + slug + ".json",
		"yah-" + slug + ".run.lock",
		"yah-" + slug + ".snapshot.index",
		"yah-" + slug + "-usage.jsonl",
		"yah-ext-out":
		return true
	}
	return false
}

func parsePromptFileName(name, slug string) (roleName string, round int, ok bool) {
	const suffix = "-prompt.md"
	if !strings.HasSuffix(name, suffix) {
		return "", 0, false
	}
	var mid string
	switch {
	case strings.HasPrefix(name, "yah-"+slug+"-"):
		mid = strings.TrimPrefix(name, "yah-"+slug+"-")
	case strings.HasPrefix(name, "orca-"+slug+"-"):
		mid = strings.TrimPrefix(name, "orca-"+slug+"-")
	default:
		return "", 0, false
	}
	mid = strings.TrimSuffix(mid, suffix)
	if mid == "" {
		return "", 0, false
	}
	if idx := strings.LastIndex(mid, "-r"); idx > 0 {
		if n, err := strconv.Atoi(mid[idx+2:]); err == nil && n >= 0 {
			return mid[:idx], n, true
		}
	}
	return mid, 0, true
}

func isFeatureLogFile(name, slug string) bool {
	if name == "yah-"+slug+"-events.jsonl" {
		return true
	}
	if !strings.HasSuffix(name, ".log") {
		return false
	}
	return strings.HasPrefix(name, "yah-preview-"+slug+"-") || strings.HasPrefix(name, "yah-"+slug+"-")
}

func shortSHA(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}
