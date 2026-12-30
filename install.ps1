<#
.SYNOPSIS
    Installs the yah binary on Windows from GitHub Releases (supports private repos via GH_TOKEN / GITHUB_TOKEN / gh auth token).
.EXAMPLE
    .\install.ps1
    .\install.ps1 -Version v0.1.0
    .\install.ps1 -Install C:\path\to\project
#>
[CmdletBinding()]
param(
    [string]$Version = "",
    [string]$Repo = "",
    [string]$InstallDir = "",
    [switch]$FromSource,
    [string]$Install = "",
    [switch]$Yes,
    [switch]$DryRun,
    [switch]$WithHooks,
    [switch]$Workspace,
    [string]$GitFlow = "",
    [switch]$NoCommit,
    [Parameter(ValueFromRemainingArguments=$true)]
    [string[]]$ExtraArgs
)

$ErrorActionPreference = "Stop"
# Ensure TLS 1.2 on Windows PowerShell 5.1.
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {}

if ([string]::IsNullOrWhiteSpace($Repo)) {
    $Repo = if ($env:YAH_REPO) { $env:YAH_REPO } else { "avganka/yet-another-harness" }
}
if ([string]::IsNullOrWhiteSpace($InstallDir)) {
    $InstallDir = if ($env:YAH_BIN_DIR) { $env:YAH_BIN_DIR } else { Join-Path $env:LOCALAPPDATA "yah\bin" }
}

New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
$BinPath = Join-Path $InstallDir "yah.exe"

function Resolve-GitHubToken {
    foreach ($name in @("YAH_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN")) {
        $val = [Environment]::GetEnvironmentVariable($name)
        if (-not [string]::IsNullOrWhiteSpace($val)) {
            return $val.Trim()
        }
    }
    $gh = Get-Command gh -ErrorAction SilentlyContinue
    if ($gh) {
        try {
            $tok = & $gh.Source auth token 2>$null
            if ($LASTEXITCODE -eq 0 -and -not [string]::IsNullOrWhiteSpace($tok)) {
                return ($tok | Out-String).Trim()
            }
        } catch {}
    }
    return ""
}

function Get-GoArch {
    $arch = $env:PROCESSOR_ARCHITECTURE
    if ($arch -eq "ARM64") { return "arm64" }
    return "amd64"
}

if ($FromSource) {
    $go = Get-Command go -ErrorAction SilentlyContinue
    if (-not $go) {
        throw "Не найден Go (нужен для сборки из исходников). Установи Go: https://go.dev/dl/"
    }
    $scriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
    $tmpBin = Join-Path $InstallDir "yah.tmp.exe"
    Push-Location $scriptDir
    try {
        $ver = (& go run ./cmd/buildversion | Out-String).Trim()
        if ($LASTEXITCODE -ne 0 -or $ver -notmatch '^[0-9A-Za-z.+_-]+$') { throw "Не удалось определить корректную версию yah: $ver" }
        $commit = "none"
        if (Get-Command git -ErrorAction SilentlyContinue) {
            $sha = (& git rev-parse --short HEAD 2>$null | Out-String).Trim()
            if ($LASTEXITCODE -eq 0 -and $sha -match '^[0-9A-Za-z._-]+$') { $commit = $sha }
        }
        $stamp = [DateTime]::UtcNow.ToString("yyyy-MM-ddTHH:mm:ssZ")
        $ldflags = "-s -w -X 'main.version=$ver' -X 'main.commit=$commit' -X 'main.date=$stamp'"
        & go build -trimpath -ldflags $ldflags -o $tmpBin ./cmd/yah
        if ($LASTEXITCODE -ne 0) { throw "Не удалось собрать yah." }
    } finally {
        Pop-Location
    }
    Move-Item -Force $tmpBin $BinPath
} else {
    $token = Resolve-GitHubToken
    $arch = Get-GoArch

    if ([string]::IsNullOrWhiteSpace($Version) -or $Version -eq "latest") {
        $apiUrl = "https://api.github.com/repos/$Repo/releases/latest"
    } else {
        $tag = if ($Version.StartsWith("v")) { $Version } else { "v$Version" }
        $apiUrl = "https://api.github.com/repos/$Repo/releases/tags/$tag"
    }

    $headers = @{
        "Accept"               = "application/vnd.github+json"
        "X-GitHub-Api-Version" = "2022-11-28"
        "User-Agent"           = "yah-installer"
    }
    if ($token) {
        $headers["Authorization"] = "Bearer $token"
    }

    try {
        $release = Invoke-RestMethod -Uri $apiUrl -Headers $headers -Method Get
    } catch {
        if (-not $token) {
            throw "Не удалось получить релиз из $Repo. Для приватного репо выполни 'gh auth login' или задай GH_TOKEN / GITHUB_TOKEN. Подробности: $_"
        }
        throw "Не удалось получить релиз из $Repo. Подробности: $_"
    }

    $tag = $release.tag_name
    $ver = $tag.TrimStart("v")
    $archiveName = "yah_${ver}_windows_${arch}.zip"

    $archiveAsset = $release.assets | Where-Object { $_.name -eq $archiveName } | Select-Object -First 1
    $checksumsAsset = $release.assets | Where-Object { $_.name -eq "checksums.txt" } | Select-Object -First 1
    if (-not $archiveAsset) { throw "В релизе $tag не найден архив $archiveName." }
    if (-not $checksumsAsset) { throw "В релизе $tag отсутствует checksums.txt." }

    $tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("yah-install-" + [System.Guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null

    try {
        $dlHeaders = @{
            "Accept"     = "application/octet-stream"
            "User-Agent" = "yah-installer"
        }
        if ($token) {
            $dlHeaders["Authorization"] = "Bearer $token"
        }

        $checksumsPath = Join-Path $tmpDir "checksums.txt"
        $archivePath = Join-Path $tmpDir $archiveName

        Invoke-WebRequest -UseBasicParsing -Uri $checksumsAsset.url -Headers $dlHeaders -OutFile $checksumsPath
        Invoke-WebRequest -UseBasicParsing -Uri $archiveAsset.url -Headers $dlHeaders -OutFile $archivePath

        $expectedHash = ""
        foreach ($line in Get-Content $checksumsPath) {
            $parts = $line.Trim() -split '\s+', 2
            if ($parts.Length -eq 2 -and $parts[1].TrimStart('*') -eq $archiveName) {
                $expectedHash = $parts[0].ToLowerInvariant()
                break
            }
        }
        if (-not $expectedHash) { throw "В checksums.txt не найдена запись для $archiveName." }

        $actualHash = (Get-FileHash -Path $archivePath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualHash -ne $expectedHash) {
            throw "Не совпала SHA-256 сумма для $archiveName (ожидалось $expectedHash, получено $actualHash)."
        }

        $extractDir = Join-Path $tmpDir "out"
        Expand-Archive -Path $archivePath -DestinationPath $extractDir -Force
        $extractedBin = Join-Path $extractDir "yah.exe"
        if (-not (Test-Path $extractedBin)) { throw "В архиве $archiveName не найден yah.exe." }

        $oldPath = "$BinPath.old"
        Remove-Item -Force $oldPath -ErrorAction SilentlyContinue
        if (Test-Path $BinPath) {
            Move-Item -Force $BinPath $oldPath
        }
        try {
            Move-Item -Force $extractedBin $BinPath
        } catch {
            if (Test-Path $oldPath) { Move-Item -Force $oldPath $BinPath -ErrorAction SilentlyContinue }
            throw
        }
        Remove-Item -Force $oldPath -ErrorAction SilentlyContinue
    } finally {
        Remove-Item -Recurse -Force $tmpDir -ErrorAction SilentlyContinue
    }
}

$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
if (-not ($userPath -split ';' | Where-Object { $_ -eq $InstallDir })) {
    $newPath = if ([string]::IsNullOrWhiteSpace($userPath)) { $InstallDir } else { "$userPath;$InstallDir" }
    [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
    $env:Path = "$env:Path;$InstallDir"
    Write-Host "Добавлено в User PATH: $InstallDir (перезапусти терминал, если yah не находится в других окнах)."
}

$installedVer = & $BinPath version
Write-Host "Установлен бинарник: $BinPath ($installedVer)"

$installArgs = @()
if (-not [string]::IsNullOrWhiteSpace($Install)) { $installArgs += $Install }
if ($Yes) { $installArgs += "--yes" }
if ($DryRun) { $installArgs += "--dry-run" }
if ($WithHooks) { $installArgs += "--with-hooks" }
if ($Workspace) { $installArgs += "--workspace" }
if (-not [string]::IsNullOrWhiteSpace($GitFlow)) { $installArgs += @("--git-flow", $GitFlow) }
if ($NoCommit) { $installArgs += "--no-commit" }
if ($ExtraArgs) { $installArgs += $ExtraArgs }

if ($installArgs.Count -gt 0) {
    & $BinPath install @installArgs
    exit $LASTEXITCODE
}

Write-Host "Дальнейшие шаги:"
Write-Host "  yah install [путь-к-проекту]  # настроить харнесс в проекте"
Write-Host "  yah sync [путь-к-проекту]     # синхронизировать харнесс в существующем проекте"
Write-Host "  yah update                    # обновить сам бинарник yah"
