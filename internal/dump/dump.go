package dump

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

// Options configures diagnostic archive creation for a feature slug.
type Options struct {
	Root          string
	Slug          string
	OutputPath    string // file path or directory; defaults to os.TempDir()
	WithArtifacts bool   // include docs/features/<slug>/*.md
	Now           func() time.Time
}

// Result describes the created diagnostic archive.
type Result struct {
	ArchivePath string   `json:"archive"`
	Files       []string `json:"files"`
	SizeBytes   int64    `json:"size_bytes"`
}

type archiveEntry struct {
	Name    string
	Content string
}

// Create builds a redacted .tar.gz diagnostic bundle for a feature.
func Create(ctx context.Context, git core.GitRunner, store core.StateStore, opts Options) (Result, error) {
	if !core.ValidSlug(opts.Slug) {
		return Result{}, errors.New("Проверь slug.")
	}
	if opts.Root == "" {
		return Result{}, errors.New("Не указан корень репозитория.")
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	secrets := core.CollectEnvSecrets(os.Environ())
	secrets = append(secrets, core.CollectDotEnvSecrets(
		filepath.Join(opts.Root, ".env"),
		filepath.Join(opts.Root, ".env.local"),
	)...)

	var entries []archiveEntry
	hasFeatureData := false

	// 1. Feature state (without secret dispatch token), only if state file exists.
	if store != nil {
		if stPath, err := store.StatePath(ctx, opts.Root, opts.Slug); err == nil {
			if _, statErr := os.Stat(stPath); statErr == nil {
				if st, err := store.Load(stPath); err == nil {
					pub := st.PublicMap()
					if pretty, err := json.MarshalIndent(pub, "", "  "); err == nil {
						entries = append(entries, archiveEntry{
							Name:    "state.json",
							Content: string(pretty) + "\n",
						})
						hasFeatureData = true
					}
				}
			}
		}
	}

	// 2. Telemetry metrics filtered to this slug.
	if git != nil {
		if commonDir, err := core.GitCommonDir(ctx, git, opts.Root); err == nil && commonDir != "" {
			metricsPath := filepath.Join(commonDir, "agent-flow-metrics.jsonl")
			if data, err := os.ReadFile(metricsPath); err == nil {
				filtered := filterMetricsBySlug(string(data), opts.Slug)
				if filtered != "" {
					entries = append(entries, archiveEntry{
						Name:    "metrics.jsonl",
						Content: filtered,
					})
					hasFeatureData = true
				}
			}
		}
	}

	// 3. Project config (.agent-flow.json).
	if data, err := os.ReadFile(filepath.Join(opts.Root, ".agent-flow.json")); err == nil {
		entries = append(entries, archiveEntry{
			Name:    "agent-flow.json",
			Content: string(data),
		})
	}

	// 4. Git status and recent log.
	if git != nil {
		var gitInfo strings.Builder
		if status, err := git.Run(ctx, opts.Root, "status", "--short", "--branch"); err == nil {
			gitInfo.WriteString("## git status --short --branch\n")
			gitInfo.WriteString(status)
			gitInfo.WriteString("\n\n")
		}
		if logOut, err := git.Run(ctx, opts.Root, "log", "--oneline", "-n", "20"); err == nil {
			gitInfo.WriteString("## git log --oneline -n 20\n")
			gitInfo.WriteString(logOut)
			gitInfo.WriteString("\n")
		}
		if gitInfo.Len() > 0 {
			entries = append(entries, archiveEntry{
				Name:    "git-info.txt",
				Content: gitInfo.String(),
			})
		}
	}

	// 5. Saved manual/handoff prompt files and preview logs in <git-dir>.
	if git != nil {
		if gitDir, err := git.Run(ctx, opts.Root, "rev-parse", "--absolute-git-dir"); err == nil && gitDir != "" {
			promptEntries := collectGlobEntries([]string{
				filepath.Join(gitDir, fmt.Sprintf("orca-%s-*-prompt.md", opts.Slug)),
				filepath.Join(gitDir, fmt.Sprintf("agent-flow-%s-*-prompt.md", opts.Slug)),
			}, "prompts/")
			logEntries := collectGlobEntries([]string{
				filepath.Join(gitDir, fmt.Sprintf("agent-flow-preview-%s-*.log", opts.Slug)),
				filepath.Join(gitDir, fmt.Sprintf("agent-flow-%s-*.log", opts.Slug)),
			}, "logs/")
			if len(promptEntries) > 0 || len(logEntries) > 0 {
				hasFeatureData = true
			}
			entries = append(entries, promptEntries...)
			entries = append(entries, logEntries...)
		}
	}

	// 6. Optional feature markdown artifacts.
	if opts.WithArtifacts {
		featureDir := filepath.Join(opts.Root, "docs", "features", opts.Slug)
		if dirEntries, err := os.ReadDir(featureDir); err == nil {
			var names []string
			for _, de := range dirEntries {
				if !de.IsDir() && strings.HasSuffix(de.Name(), ".md") {
					names = append(names, de.Name())
				}
			}
			sort.Strings(names)
			for _, name := range names {
				if data, err := os.ReadFile(filepath.Join(featureDir, name)); err == nil {
					entries = append(entries, archiveEntry{
						Name:    "artifacts/" + name,
						Content: string(data),
					})
					hasFeatureData = true
				}
			}
		}
	}

	if !hasFeatureData {
		return Result{}, fmt.Errorf("Не найдено данных для дампа фичи %q.", opts.Slug)
	}

	outPath, err := resolveOutputPath(opts.OutputPath, opts.Slug, nowFn())
	if err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return Result{}, err
	}

	fileNames, sizeBytes, err := writeTarGz(outPath, opts.Slug, entries, secrets, nowFn())
	if err != nil {
		return Result{}, err
	}
	return Result{
		ArchivePath: outPath,
		Files:       fileNames,
		SizeBytes:   sizeBytes,
	}, nil
}

func collectGlobEntries(patterns []string, archivePrefix string) []archiveEntry {
	seen := map[string]bool{}
	var paths []string
	for _, pattern := range patterns {
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			clean := filepath.Clean(m)
			if !seen[clean] {
				seen[clean] = true
				paths = append(paths, clean)
			}
		}
	}
	sort.Strings(paths)
	var out []archiveEntry
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			out = append(out, archiveEntry{
				Name:    archivePrefix + filepath.Base(p),
				Content: string(data),
			})
		}
	}
	return out
}

func resolveOutputPath(raw, slug string, now time.Time) (string, error) {
	defaultName := fmt.Sprintf("agent-flow-dump-%s-%s.tar.gz", slug, now.Format("20060102-150405"))
	if strings.TrimSpace(raw) == "" {
		return filepath.Join(os.TempDir(), defaultName), nil
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(abs); err == nil && info.IsDir() {
		return filepath.Join(abs, defaultName), nil
	}
	if strings.HasSuffix(raw, string(filepath.Separator)) || strings.HasSuffix(raw, "/") {
		return filepath.Join(abs, defaultName), nil
	}
	return abs, nil
}

func filterMetricsBySlug(raw, slug string) string {
	var b strings.Builder
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
			continue
		}
		if s, _ := obj["slug"].(string); s == slug {
			b.WriteString(trimmed)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func writeTarGz(outPath, slug string, entries []archiveEntry, secrets []string, modTime time.Time) (names []string, size int64, retErr error) {
	tmp, err := os.CreateTemp(filepath.Dir(outPath), ".agent-flow-dump-*.tmp")
	if err != nil {
		return nil, 0, err
	}
	tmpPath := tmp.Name()
	gz := gzip.NewWriter(tmp)
	tw := tar.NewWriter(gz)
	closed := false
	defer func() {
		if !closed {
			_ = tw.Close()
			_ = gz.Close()
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	prefix := "dump-" + slug + "/"
	names = make([]string, 0, len(entries))
	for _, entry := range entries {
		redacted := core.RedactWithSecrets(entry.Content, secrets)
		data := []byte(redacted)
		hdr := &tar.Header{
			Name:    prefix + entry.Name,
			Mode:    0o644,
			Size:    int64(len(data)),
			ModTime: modTime,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, 0, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, 0, err
		}
		names = append(names, entry.Name)
	}

	if err := tw.Close(); err != nil {
		return nil, 0, err
	}
	if err := gz.Close(); err != nil {
		return nil, 0, err
	}
	if err := tmp.Close(); err != nil {
		return nil, 0, err
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		return nil, 0, err
	}
	closed = true

	info, err := os.Stat(outPath)
	if err != nil {
		return names, 0, err
	}
	return names, info.Size(), nil
}
