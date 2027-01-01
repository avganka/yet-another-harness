package worktree

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"yah/internal/core"
)

// IncludeFileName is the gitignore-syntax file listing local files to copy into new worktrees.
const IncludeFileName = ".worktreeinclude"

const includedManifestFile = "yah-worktreeinclude.json"

// IncludedPaths returns sorted relative paths in sourceRoot matched by .worktreeinclude.
// Patterns follow gitignore syntax (including negations) and match both tracked and ignored files.
func IncludedPaths(ctx context.Context, git core.GitRunner, sourceRoot string) ([]string, error) {
	includePath := filepath.Join(sourceRoot, IncludeFileName)
	info, err := os.Stat(includePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, nil
	}
	absInclude, err := filepath.Abs(includePath)
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(absInclude); err == nil {
		absInclude = resolved
	}
	exactLiterals, err := loadExactIncludeLiterals(absInclude)
	if err != nil {
		return nil, err
	}
	raw, err := git.RunRaw(
		ctx, sourceRoot,
		"ls-files", "--cached", "--others", "--ignored", "--deduplicate", "-z",
		"--exclude-from="+absInclude,
	)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var paths []string
	for _, entry := range strings.Split(raw, "\x00") {
		if entry == "" || entry == IncludeFileName {
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(entry))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
			continue
		}
		if core.IsSecretPath(clean) && !exactLiterals[clean] {
			continue
		}
		if !seen[clean] {
			seen[clean] = true
			paths = append(paths, clean)
		}
	}
	sort.Strings(paths)
	return paths, nil
}

func loadExactIncludeLiterals(includePath string) (map[string]bool, error) {
	data, err := os.ReadFile(includePath)
	if err != nil {
		return nil, err
	}
	literals := make(map[string]bool)
	for _, rawLine := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") || strings.HasSuffix(line, "/") {
			continue
		}
		if strings.ContainsAny(line, "*?[") {
			continue
		}
		for strings.HasPrefix(line, "./") || strings.HasPrefix(line, "/") {
			line = strings.TrimPrefix(line, "./")
			line = strings.TrimPrefix(line, "/")
		}
		clean := filepath.ToSlash(filepath.Clean(line))
		if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
			continue
		}
		literals[clean] = true
	}
	return literals, nil
}

// CopyIncludedFiles copies files matched by sourceRoot/.worktreeinclude into targetRoot.
// Existing destination files are never overwritten, making retries idempotent.
// Copied file digests are recorded in the target worktree's git-dir manifest so
// unmodified copies do not block cleanup later.
func CopyIncludedFiles(ctx context.Context, git core.GitRunner, sourceRoot, targetRoot string) ([]string, error) {
	if sourceRoot == "" || targetRoot == "" {
		return nil, nil
	}
	resolvedSrc, err := filepath.EvalSymlinks(sourceRoot)
	if err != nil {
		resolvedSrc = filepath.Clean(sourceRoot)
	}
	resolvedDst, err := filepath.EvalSymlinks(targetRoot)
	if err != nil {
		resolvedDst = filepath.Clean(targetRoot)
	}
	if resolvedSrc == resolvedDst {
		return nil, nil
	}

	paths, err := IncludedPaths(ctx, git, resolvedSrc)
	if err != nil || len(paths) == 0 {
		return nil, err
	}

	manifest := loadIncludedManifest(ctx, git, resolvedDst)
	if manifest == nil {
		manifest = map[string]string{}
	}
	manifestDirty := false
	var copied []string

	for _, rel := range paths {
		srcPath := filepath.Join(resolvedSrc, filepath.FromSlash(rel))
		info, lerr := os.Lstat(srcPath)
		if lerr != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		resolvedFile, rerr := filepath.EvalSymlinks(srcPath)
		if rerr != nil {
			continue
		}
		relCheck, rerr := filepath.Rel(resolvedSrc, resolvedFile)
		if rerr != nil || strings.HasPrefix(relCheck, "..") {
			continue
		}

		dstPath := filepath.Join(resolvedDst, filepath.FromSlash(rel))
		if _, serr := os.Lstat(dstPath); serr == nil {
			continue
		} else if !os.IsNotExist(serr) {
			return copied, serr
		}

		if err := copyFilePreservingMode(resolvedFile, dstPath, info.Mode().Perm()); err != nil {
			if manifestDirty {
				_ = saveIncludedManifest(ctx, git, resolvedDst, manifest)
			}
			return copied, err
		}
		copied = append(copied, rel)
		if dig, ok, derr := core.FileDigest(dstPath); derr == nil && ok {
			manifest[rel] = dig
			manifestDirty = true
		}
	}

	if manifestDirty {
		_ = saveIncludedManifest(ctx, git, resolvedDst, manifest)
	}
	return copied, nil
}

func copyFilePreservingMode(srcPath, dstPath string, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".worktreeinclude-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func includedManifestPath(ctx context.Context, git core.GitRunner, wtRoot string) (string, error) {
	gitDir, err := git.Run(ctx, wtRoot, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	return filepath.Join(gitDir, includedManifestFile), nil
}

func loadIncludedManifest(ctx context.Context, git core.GitRunner, wtRoot string) map[string]string {
	path, err := includedManifestPath(ctx, git, wtRoot)
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out map[string]string
	if err := json.Unmarshal(data, &out); err != nil {
		return nil
	}
	return out
}

func saveIncludedManifest(ctx context.Context, git core.GitRunner, wtRoot string, manifest map[string]string) error {
	path, err := includedManifestPath(ctx, git, wtRoot)
	if err != nil {
		return err
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	return core.WriteFileAtomic(path, data, 0o600)
}

// purgeUnmodifiedIncluded removes ignored files that were copied via .worktreeinclude
// and still match their recorded digest (user-edited or tracked/committed copies are preserved).
func purgeUnmodifiedIncluded(ctx context.Context, git core.GitRunner, resolvedRoot string) {
	manifest := loadIncludedManifest(ctx, git, resolvedRoot)
	if len(manifest) == 0 {
		return
	}
	for rel, recordedDigest := range manifest {
		clean := filepath.ToSlash(filepath.Clean(rel))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
			continue
		}
		// Never delete a file if it is tracked by Git or no longer ignored.
		if _, _, code, err := git.RunWithEnv(ctx, resolvedRoot, nil, "", "ls-files", "--error-unmatch", "--", clean); err == nil && code == 0 {
			continue
		}
		if _, _, code, err := git.RunWithEnv(ctx, resolvedRoot, nil, "", "check-ignore", "-q", "--", clean); err != nil || code != 0 {
			continue
		}
		target := filepath.Join(resolvedRoot, filepath.FromSlash(clean))
		info, err := os.Lstat(target)
		if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		dig, ok, err := core.FileDigest(target)
		if err != nil || !ok || dig != recordedDigest {
			continue
		}
		_ = os.Remove(target)
		pruneEmptyParents(filepath.Dir(target), resolvedRoot)
	}
}

func pruneEmptyParents(dir, stopAt string) {
	for dir != stopAt && strings.HasPrefix(dir, stopAt+string(filepath.Separator)) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
