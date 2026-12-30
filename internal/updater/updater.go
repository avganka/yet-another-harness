package updater

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	// DefaultRepo is the GitHub repository hosting yah releases.
	DefaultRepo = "avganka/yet-another-harness"
	// DefaultAPIBaseURL is the GitHub REST API base URL.
	DefaultAPIBaseURL = "https://api.github.com"
	maxAssetBytes     = 128 << 20 // 128 MiB safety cap for downloaded/extracted release assets
)

// Options configures a self-update invocation (`yah update`).
type Options struct {
	CurrentVersion string
	TargetVersion  string // "", "latest", or a tag like "v0.1.0" / "0.1.0"
	Repo           string // "owner/repo"; defaults to YAH_REPO or DefaultRepo
	Token          string // optional override; otherwise resolved from env or `gh auth token`
	CheckOnly      bool
	Force          bool
	GOOS           string // defaults to runtime.GOOS
	GOARCH         string // defaults to runtime.GOARCH
	ExecutablePath string // defaults to os.Executable()
	APIBaseURL     string // defaults to DefaultAPIBaseURL
	HTTPClient     *http.Client
	Stdout         io.Writer
	Stderr         io.Writer
}

// Result describes the outcome of Run.
type Result struct {
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	Updated        bool   `json:"updated"`
	UpToDate       bool   `json:"up_to_date"`
	ExecutablePath string `json:"executable_path,omitempty"`
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	URL                string `json:"url"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Run checks GitHub Releases for yah and (unless CheckOnly) atomically replaces the current binary.
func Run(ctx context.Context, opts Options) (*Result, error) {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	repo := strings.TrimSpace(opts.Repo)
	if repo == "" {
		repo = strings.TrimSpace(os.Getenv("YAH_REPO"))
	}
	if repo == "" {
		repo = DefaultRepo
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = DefaultAPIBaseURL
	}
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := opts.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	token := strings.TrimSpace(opts.Token)
	if token == "" {
		token = ResolveToken(ctx)
	}
	client := opts.HTTPClient
	if client == nil {
		client = newHTTPClient()
	}

	release, err := fetchRelease(ctx, client, apiBase, repo, opts.TargetVersion, token)
	if err != nil {
		return nil, err
	}

	curNorm := NormalizeVersion(opts.CurrentVersion)
	latestNorm := NormalizeVersion(release.TagName)
	res := &Result{
		CurrentVersion: opts.CurrentVersion,
		LatestVersion:  release.TagName,
	}

	local := strings.HasSuffix(opts.CurrentVersion, "-dirty") || strings.Contains(opts.CurrentVersion, "-rc.") || strings.Contains(opts.CurrentVersion, "+dev.") || regexp.MustCompile(`-[0-9]+-g[0-9a-f]+(-dirty)?$`).MatchString(opts.CurrentVersion)
	if local && (opts.CheckOnly || !opts.Force) && (opts.TargetVersion == "" || opts.TargetVersion == "latest") {
		fmt.Fprintf(stdout, "Установлена локальная dev/RC сборка yah %s. Последний стабильный релиз %s. Для перехода на него выполни yah update --force.\n", opts.CurrentVersion, release.TagName)
		return res, nil
	}
	if !opts.Force && curNorm != "" && curNorm != "dev" && curNorm == latestNorm {
		res.UpToDate = true
		fmt.Fprintf(stdout, "Уже установлена актуальная версия yah %s.\n", release.TagName)
		return res, nil
	}

	if opts.CheckOnly {
		fmt.Fprintf(stdout, "Доступно обновление: yah %s → %s\n", displayVersion(opts.CurrentVersion), release.TagName)
		return res, nil
	}

	archiveName := ArchiveName(release.TagName, goos, goarch)
	archiveAsset, ok := findAsset(release.Assets, archiveName)
	if !ok {
		return nil, fmt.Errorf("В релизе %s не найден архив %s (платформа %s/%s).", release.TagName, archiveName, goos, goarch)
	}
	checksumsAsset, hasChecksums := findAsset(release.Assets, "checksums.txt")
	if !hasChecksums {
		return nil, fmt.Errorf("В релизе %s отсутствует checksums.txt — обновление прервано из соображений безопасности.", release.TagName)
	}

	checksumsData, err := downloadAsset(ctx, client, checksumsAsset, token)
	if err != nil {
		return nil, fmt.Errorf("Не удалось скачать checksums.txt: %w", err)
	}
	expectedHash, ok := parseChecksum(checksumsData, archiveName)
	if !ok {
		return nil, fmt.Errorf("В checksums.txt не найдена контрольная сумма для %s.", archiveName)
	}

	archiveData, err := downloadAsset(ctx, client, archiveAsset, token)
	if err != nil {
		return nil, fmt.Errorf("Не удалось скачать %s: %w", archiveName, err)
	}
	actualHash := sha256Hex(archiveData)
	if !strings.EqualFold(actualHash, expectedHash) {
		return nil, fmt.Errorf("Не совпала SHA-256 сумма для %s: ожидалось %s, получено %s.", archiveName, expectedHash, actualHash)
	}

	binaryName := "yah"
	if goos == "windows" {
		binaryName = "yah.exe"
	}
	var binaryBytes []byte
	if strings.HasSuffix(archiveName, ".zip") {
		binaryBytes, err = extractBinaryFromZip(archiveData, binaryName)
	} else {
		binaryBytes, err = extractBinaryFromTarGz(archiveData, binaryName)
	}
	if err != nil {
		return nil, err
	}

	execPath := opts.ExecutablePath
	if execPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("Не удалось определить путь текущего бинарника: %w", err)
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		execPath = exe
	}

	if err := replaceBinaryAtomically(execPath, binaryBytes, goos); err != nil {
		return nil, err
	}

	res.Updated = true
	res.ExecutablePath = execPath
	fmt.Fprintf(stdout, "Обновлено: yah %s → %s (%s)\n", displayVersion(opts.CurrentVersion), release.TagName, execPath)
	fmt.Fprintln(stdout, "Чтобы синхронизировать файлы харнесса в проекте, выполни: yah sync")
	return res, nil
}

// ArchiveName builds the release archive filename for the given tag and platform.
func ArchiveName(tag, goos, goarch string) string {
	ver := strings.TrimPrefix(strings.TrimSpace(tag), "v")
	ext := "tar.gz"
	if goos == "windows" {
		ext = "zip"
	}
	return fmt.Sprintf("yah_%s_%s_%s.%s", ver, goos, goarch, ext)
}

// NormalizeVersion strips a leading "v" and whitespace for comparison.
func NormalizeVersion(v string) string {
	return strings.TrimPrefix(strings.TrimSpace(v), "v")
}

// ResolveToken finds a GitHub token from env vars or `gh auth token`.
func ResolveToken(ctx context.Context) string {
	for _, key := range []string{"YAH_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"} {
		if val := strings.TrimSpace(os.Getenv(key)); val != "" {
			return val
		}
	}
	ghPath, err := exec.LookPath("gh")
	if err != nil {
		return ""
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cmdCtx, ghPath, "auth", "token").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 120 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("слишком много редиректов")
			}
			// Strip GitHub auth/accept headers when redirected to S3 signed URLs.
			if len(via) > 0 && req.URL.Host != via[0].URL.Host {
				req.Header.Del("Authorization")
				req.Header.Del("Accept")
			}
			return nil
		},
	}
}

func fetchRelease(ctx context.Context, client *http.Client, apiBase, repo, targetVersion, token string) (*githubRelease, error) {
	var endpoint string
	v := strings.TrimSpace(targetVersion)
	if v == "" || strings.EqualFold(v, "latest") {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
	} else {
		if !strings.HasPrefix(v, "v") {
			v = "v" + v
		}
		endpoint = fmt.Sprintf("%s/repos/%s/releases/tags/%s", apiBase, repo, v)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "yah-updater")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Не удалось обратиться к GitHub API: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			if token == "" {
				return nil, fmt.Errorf("GitHub вернул %d для %s. Если репозиторий приватный, авторизуйся через `gh auth login` или задай GH_TOKEN / GITHUB_TOKEN.", resp.StatusCode, repo)
			}
			if resp.StatusCode == http.StatusNotFound {
				if v != "" && !strings.EqualFold(v, "latest") {
					return nil, fmt.Errorf("Релиз %s не найден в %s (или у токена нет доступа к репозиторию).", v, repo)
				}
				return nil, fmt.Errorf("В %s не найдено опубликованных релизов (или у токена нет доступа).", repo)
			}
		}
		return nil, fmt.Errorf("GitHub API вернул HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var rel githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("Не удалось разобрать ответ GitHub API: %w", err)
	}
	if rel.TagName == "" {
		return nil, errors.New("GitHub API вернул релиз без tag_name.")
	}
	return &rel, nil
}

func findAsset(assets []githubAsset, name string) (githubAsset, bool) {
	for _, a := range assets {
		if a.Name == name {
			return a, true
		}
	}
	return githubAsset{}, false
}

func downloadAsset(ctx context.Context, client *http.Client, asset githubAsset, token string) ([]byte, error) {
	// Prefer the API asset URL so private repository downloads work with Bearer auth.
	downloadURL := asset.URL
	useOctetStream := true
	if downloadURL == "" {
		downloadURL = asset.BrowserDownloadURL
		useOctetStream = false
	}
	if downloadURL == "" {
		return nil, fmt.Errorf("У ассета %s отсутствует URL для скачивания.", asset.Name)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "yah-updater")
	if useOctetStream {
		req.Header.Set("Accept", "application/octet-stream")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return readLimited(resp.Body, maxAssetBytes)
}

func readLimited(r io.Reader, maxBytes int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("Размер файла превышает допустимый лимит (%d МБ).", maxBytes>>20)
	}
	return data, nil
}

func parseChecksum(data []byte, filename string) (string, bool) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == filename {
			return fields[0], true
		}
	}
	return "", false
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func extractBinaryFromTarGz(archive []byte, targetName string) ([]byte, error) {
	gzr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("Не удалось распаковать gzip-архив: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("Ошибка чтения tar-архива: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if filepath.Base(hdr.Name) == targetName {
			return readLimited(tr, maxAssetBytes)
		}
	}
	return nil, fmt.Errorf("В архиве не найден бинарник %s.", targetName)
}

func extractBinaryFromZip(archive []byte, targetName string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, fmt.Errorf("Не удалось распаковать zip-архив: %w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if strings.EqualFold(filepath.Base(f.Name), targetName) {
			rc, err := f.Open()
			if err != nil {
				return nil, fmt.Errorf("Не удалось открыть %s в zip-архиве: %w", f.Name, err)
			}
			defer rc.Close()
			return readLimited(rc, maxAssetBytes)
		}
	}
	return nil, fmt.Errorf("В zip-архиве не найден бинарник %s.", targetName)
}

func replaceBinaryAtomically(targetPath string, content []byte, goos string) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("Не удалось создать директорию %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".yah-update-*")
	if err != nil {
		return fmt.Errorf("Не удалось создать временный файл в %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("Не удалось записать новый бинарник: %w", err)
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("Не удалось выставить права на исполнение: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("Не удалось закрыть временный файл: %w", err)
	}

	if goos == "windows" {
		// On Windows a running .exe cannot be overwritten directly,
		// but it can be renamed aside before moving the new binary into place.
		oldPath := targetPath + ".old"
		_ = os.Remove(oldPath)
		if _, statErr := os.Stat(targetPath); statErr == nil {
			if err := os.Rename(targetPath, oldPath); err != nil {
				return fmt.Errorf("Не удалось переместить старый бинарник %s: %w", targetPath, err)
			}
		}
		if err := os.Rename(tmpPath, targetPath); err != nil {
			// Best-effort rollback if the second rename fails.
			_ = os.Rename(oldPath, targetPath)
			return fmt.Errorf("Не удалось заменить бинарник %s: %w", targetPath, err)
		}
		_ = os.Remove(oldPath) // may remain until next run if currently locked
		cleanup = false
		return nil
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		return fmt.Errorf("Не удалось заменить бинарник %s: %w", targetPath, err)
	}
	cleanup = false
	return nil
}

func displayVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "dev"
	}
	return v
}
