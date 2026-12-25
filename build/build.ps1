#requires -Version 5.1
<#
.SYNOPSIS
  Build and package the native Windows port of Pengpai Backup.

.DESCRIPTION
  Compiles the clean-room Go management backend into a Windows PE executable,
  stages the ported protocol scripts, bundles an official Windows embeddable
  CPython plus the Windows wheels needed by the protocol, and writes a portable
  zip. No WSL, Docker, administrator rights, or system Python installation is
  required at runtime.

  The tool cache defaults to %TEMP%\pengpai-tools. See README.md in this
  directory for the expected layout and pinned versions.
#>
[CmdletBinding()]
param(
    [string]$OutputDir = (Join-Path $PSScriptRoot '..\dist'),
    [string]$GoExe = '',
    [string]$PythonEmbedDir = (Join-Path ([IO.Path]::GetTempPath()) 'pengpai-tools\python-embed'),
    [string]$PythonPackagesDir = (Join-Path ([IO.Path]::GetTempPath()) 'pengpai-tools\pydeps'),
    [string]$WebDir = '',
    [string]$Version = '1.0.0-port1',
    [string]$AppName = 'Pengpai-Windows-x64',
    [switch]$SkipZip
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

function Resolve-FullPath([string]$Path) {
    return [IO.Path]::GetFullPath($Path).TrimEnd('\')
}

function Copy-Tree([string]$Source, [string]$Dest) {
    if (-not (Test-Path -LiteralPath $Source)) {
        throw "Required path does not exist: $Source"
    }
    New-Item -ItemType Directory -Force -Path $Dest | Out-Null
    # Robocopy copies the children of Source into Dest (no extra nested copy),
    # handles long paths, and skips non-reproducible Python bytecode caches.
    # Exit codes 0..7 are successful; >=8 is a real copy error.
    $arguments = @(
        $Source, $Dest, '/E', '/COPY:DAT', '/DCOPY:DAT', '/R:1', '/W:1',
        '/NFL', '/NDL', '/NJH', '/NJS', '/NP',
        '/XD', '__pycache__', '.pytest_cache', '/XF', '*.pyc', '*.pyo', '.unpacked'
    )
    & robocopy.exe @arguments | Out-Null
    $copyExit = $LASTEXITCODE
    if ($copyExit -ge 8) { throw "robocopy failed ($copyExit): $Source -> $Dest" }
    $global:LASTEXITCODE = 0
}

$NativeRoot = Resolve-FullPath (Join-Path $PSScriptRoot '..')
$SourceDir = Join-Path $NativeRoot 'src'
$DesktopDir = Join-Path $NativeRoot 'desktop'
$ProtocolDir = Join-Path $NativeRoot 'protocol'
$PublicRoot = Join-Path $NativeRoot 'public-root.json'
$OutputDir = Resolve-FullPath $OutputDir
if (-not $PythonEmbedDir) { $PythonEmbedDir = Join-Path ([IO.Path]::GetTempPath()) 'pengpai-tools\python-embed' }
if (-not $PythonPackagesDir) { $PythonPackagesDir = Join-Path ([IO.Path]::GetTempPath()) 'pengpai-tools\pydeps' }
$PythonEmbedDir = Resolve-FullPath $PythonEmbedDir
$PythonPackagesDir = Resolve-FullPath $PythonPackagesDir

if (-not $GoExe) {
    $cmd = Get-Command go.exe -ErrorAction SilentlyContinue
    if ($cmd) { $GoExe = $cmd.Source }
    else { $GoExe = Join-Path ([IO.Path]::GetTempPath()) 'pengpai-tools\go\bin\go.exe' }
}
if (-not (Test-Path -LiteralPath $GoExe)) { throw "Go compiler not found: $GoExe" }
if (-not (Test-Path -LiteralPath (Join-Path $SourceDir 'go.mod'))) { throw "Go module not found under $SourceDir" }
if (-not (Test-Path -LiteralPath (Join-Path $PythonEmbedDir 'python.exe'))) { throw "Embeddable Python not found: $PythonEmbedDir" }
if (-not (Test-Path -LiteralPath $PythonPackagesDir)) { throw "Python package directory not found: $PythonPackagesDir" }
if (-not (Test-Path -LiteralPath $PublicRoot)) { throw "Pinned public root JSON not found: $PublicRoot" }

$stageBase = Join-Path ([IO.Path]::GetTempPath()) ('pengpai-build-' + [Guid]::NewGuid().ToString('N').Substring(0, 10))
$appDir = Join-Path $stageBase $AppName
New-Item -ItemType Directory -Force -Path $appDir | Out-Null

Write-Host "[1/7] Building native Go backend..."
$exePath = Join-Path $appDir 'pengpai-win.exe'
$oldGoos = $env:GOOS; $oldGoarch = $env:GOARCH; $oldCgo = $env:CGO_ENABLED
try {
    $env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
    if (-not $env:GOCACHE) { $env:GOCACHE = Join-Path ([IO.Path]::GetTempPath()) 'pengpai-gocache' }
    Push-Location $SourceDir
    try {
        & $GoExe build -trimpath -buildvcs=false -ldflags '-s -w' -o $exePath .
        if ($LASTEXITCODE -ne 0) { throw "go build failed with exit code $LASTEXITCODE" }
    } finally { Pop-Location }
} finally {
    $env:GOOS = $oldGoos; $env:GOARCH = $oldGoarch; $env:CGO_ENABLED = $oldCgo
}
if (-not (Test-Path -LiteralPath $exePath)) { throw 'Go build produced no executable' }

Write-Host "[2/7] Building native Windows desktop shell (WebView2 + tray)..."
if (-not (Test-Path -LiteralPath (Join-Path $DesktopDir 'go.mod'))) { throw "Desktop Go module not found under $DesktopDir" }
if (-not (Test-Path -LiteralPath (Join-Path $DesktopDir 'vendor'))) { throw "Desktop vendored dependencies not found under $DesktopDir\vendor" }
$desktopExe = Join-Path $appDir 'pengpai-desktop.exe'
try {
    $env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
    if (-not $env:GOCACHE) { $env:GOCACHE = Join-Path ([IO.Path]::GetTempPath()) 'pengpai-gocache' }
    Push-Location $DesktopDir
    try {
        & $GoExe build -mod=vendor -trimpath -buildvcs=false -ldflags '-H=windowsgui -s -w' -o $desktopExe .
        if ($LASTEXITCODE -ne 0) { throw "desktop go build failed with exit code $LASTEXITCODE" }
    } finally { Pop-Location }
} finally {
    $env:GOOS = $oldGoos; $env:GOARCH = $oldGoarch; $env:CGO_ENABLED = $oldCgo
}
if (-not (Test-Path -LiteralPath $desktopExe)) { throw 'Go build produced no desktop executable' }

Write-Host "[3/7] Staging ported Python protocol..."
$protocolOut = Join-Path $appDir 'protocol'
New-Item -ItemType Directory -Force -Path $protocolOut | Out-Null
Copy-Item -Path (Join-Path $ProtocolDir '*.py') -Destination $protocolOut -Force
# 1.1.45 diagnostics ship a JSON field whitelist consumed at runtime.
Copy-Item -Path (Join-Path $ProtocolDir '*.json') -Destination $protocolOut -Force
Copy-Item -Path (Join-Path $ProtocolDir '*.pem') -Destination $protocolOut -Force
if (Test-Path -LiteralPath (Join-Path $ProtocolDir 'kcp-reference')) {
    Copy-Tree (Join-Path $ProtocolDir 'kcp-reference') (Join-Path $protocolOut 'kcp-reference')
}

Write-Host "[4/7] Staging embeddable CPython 3.12..."
$runtimeOut = Join-Path $appDir 'runtime'
Copy-Tree $PythonEmbedDir $runtimeOut
$siteOut = Join-Path $runtimeOut 'Lib\site-packages'
New-Item -ItemType Directory -Force -Path $siteOut | Out-Null
# Only runtime dependencies of the protocol are bundled here. Their binary files
# are Windows amd64 wheels; nothing is copied from the Linux runtime in app.tgz.
$packages = @('cryptography', 'cffi', 'pycparser', 'requests', 'urllib3', 'certifi', 'charset_normalizer', 'idna')
foreach ($package in $packages) {
    $from = Join-Path $PythonPackagesDir $package
    if (-not (Test-Path -LiteralPath $from)) { throw "Missing Python runtime package: $package in $PythonPackagesDir" }
    Copy-Tree $from (Join-Path $siteOut $package)
}
$packageSet = @{}
foreach ($package in $packages) { $packageSet[$package.Replace('-', '_').ToLowerInvariant()] = $true }
foreach ($metadata in Get-ChildItem -LiteralPath $PythonPackagesDir -Directory -Filter '*.dist-info' -ErrorAction SilentlyContinue) {
    $distName = ($metadata.Name -split '-')[0].Replace('-', '_').ToLowerInvariant()
    if ($packageSet.ContainsKey($distName)) { Copy-Tree $metadata.FullName (Join-Path $siteOut $metadata.Name) }
}
Get-ChildItem -LiteralPath $PythonPackagesDir -Filter '*.pyd' -File -ErrorAction SilentlyContinue |
    Copy-Item -Destination $siteOut -Force
# Embeddable Python reads only ._pth paths when that file is present. Do not rely
# on PYTHONPATH (it is ignored in this mode).
# The script directory is NOT added automatically in ._pth mode (script
# imports work, sibling modules do not). Add the app's sibling protocol dir.
$pth = @('python312.zip', '.', 'Lib\site-packages', '..\protocol', 'import site')
Set-Content -LiteralPath (Join-Path $runtimeOut 'python312._pth') -Value $pth -Encoding Ascii

Write-Host "[5/7] Staging public trust data, frontend and docs..."
Copy-Item -LiteralPath $PublicRoot -Destination (Join-Path $appDir 'public-root.json') -Force
if ($WebDir) {
    if (-not (Test-Path -LiteralPath $WebDir)) { throw "WebDir not found: $WebDir" }
    Copy-Tree $WebDir (Join-Path $appDir 'web')
}
$readme = Join-Path $NativeRoot 'README-WINDOWS.md'
if (Test-Path -LiteralPath $readme) { Copy-Item -LiteralPath $readme -Destination (Join-Path $appDir 'README.md') -Force }
$start = Join-Path $NativeRoot 'start.cmd'
if (Test-Path -LiteralPath $start) { Copy-Item -LiteralPath $start -Destination (Join-Path $appDir 'start.cmd') -Force }
$icon = Join-Path $NativeRoot 'pengpai.ico'
if (Test-Path -LiteralPath $icon) { Copy-Item -LiteralPath $icon -Destination (Join-Path $appDir 'pengpai.ico') -Force }
$checksums = Join-Path $NativeRoot 'checksums.json'
if (Test-Path -LiteralPath $checksums) { Copy-Item -LiteralPath $checksums -Destination (Join-Path $appDir 'checksums.json') -Force }
# Optional upstream Apple CLI tools populated by build\fetch-apple-tools.ps1.
# They are not committed/redistributed by this repository; if present, include
# them so the Apple adapter can run from the packaged app directory.
$appleKit = Join-Path $NativeRoot 'apple-kit'
$appleBackupTool = Join-Path $appleKit 'bin\idevicebackup2.exe'
if (Test-Path -LiteralPath $appleBackupTool) {
    Write-Host 'Staging optional Apple libimobiledevice tools...'
    Copy-Tree $appleKit (Join-Path $appDir 'apple-kit')
}
# Native SMB helper (pure Go, Windows amd64), compiled from the vendored source
# so a fresh clone needs no checked-in executable. The backend detects it next
# to the main executable and starts it for phone backup storage.
$smbDir = Join-Path $NativeRoot 'smb'
$smbOut = Join-Path $appDir 'pengpai-smbd.exe'
if (-not (Test-Path -LiteralPath (Join-Path $smbDir 'go.mod'))) { throw "SMB helper Go module not found under $smbDir" }
if (-not (Test-Path -LiteralPath (Join-Path $smbDir 'vendor'))) { throw "SMB helper vendored dependencies not found under $smbDir\vendor" }
Write-Host "Building native SMB helper from source..."
try {
    $env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
    if (-not $env:GOCACHE) { $env:GOCACHE = Join-Path ([IO.Path]::GetTempPath()) 'pengpai-gocache' }
    Push-Location $smbDir
    try {
        & $GoExe build -mod=vendor -trimpath -buildvcs=false -ldflags '-s -w' -o $smbOut .
        if ($LASTEXITCODE -ne 0) { throw "SMB helper go build failed with exit code $LASTEXITCODE" }
    } finally { Pop-Location }
} finally {
    $env:GOOS = $oldGoos; $env:GOARCH = $oldGoarch; $env:CGO_ENABLED = $oldCgo
}
if (-not (Test-Path -LiteralPath $smbOut)) { throw 'Go build produced no SMB helper executable' }
Write-Host "Built native SMB helper: $smbOut"
$licensesOut = Join-Path $appDir 'licenses'
New-Item -ItemType Directory -Force -Path $licensesOut | Out-Null
foreach ($licenseSource in @(
    @{ From = 'smb\internal\smbserver\LICENSE'; To = 'smbserver-LICENSE.txt' },
    @{ From = 'smb\vendor\golang.org\x\crypto\LICENSE'; To = 'golang-x-crypto-LICENSE.txt' },
    @{ From = 'smb\vendor\golang.org\x\crypto\PATENTS'; To = 'golang-x-crypto-PATENTS.txt' },
    @{ From = 'desktop\vendor\github.com\jchv\go-webview2\LICENSE'; To = 'go-webview2-LICENSE.txt' },
    @{ From = 'desktop\vendor\github.com\jchv\go-winloader\LICENSE.md'; To = 'go-winloader-LICENSE.txt' },
    @{ From = 'desktop\vendor\golang.org\x\sys\LICENSE'; To = 'golang-x-sys-LICENSE.txt' },
    @{ From = 'desktop\vendor\golang.org\x\sys\PATENTS'; To = 'golang-x-sys-PATENTS.txt' }
)) {
    $from = Join-Path $NativeRoot $licenseSource.From
    if (Test-Path -LiteralPath $from) { Copy-Item -LiteralPath $from -Destination (Join-Path $licensesOut $licenseSource.To) -Force }
}
foreach ($notice in @('THIRD-PARTY-NOTICES.md', 'LICENSE', 'NOTICE')) {
    $noticePath = Join-Path $NativeRoot $notice
    if (Test-Path -LiteralPath $noticePath) { Copy-Item -LiteralPath $noticePath -Destination (Join-Path $appDir $notice) -Force }
}

Write-Host "[6/7] Writing checksums and publishing to $OutputDir..."
$files = Get-ChildItem -LiteralPath $appDir -Recurse -File | Sort-Object FullName
$lines = foreach ($file in $files) {
    $hash = (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
    $rel = $file.FullName.Substring($appDir.Length + 1).Replace('\', '/')
    "$hash  $rel"
}
$lines | Set-Content -LiteralPath (Join-Path $appDir 'SHA256SUMS.txt') -Encoding Ascii
New-Item -ItemType Directory -Force -Path $OutputDir | Out-Null
# The destination may already exist from a previous run. Publish a fresh
# versioned folder so existing files never have to be overwritten in place.
$publishedDir = Join-Path $OutputDir $AppName
if (Test-Path -LiteralPath $publishedDir) {
    $publishedDir = Join-Path $OutputDir ($AppName + '-' + (Get-Date -Format 'yyyyMMdd-HHmmss'))
}
Copy-Tree $appDir $publishedDir
Write-Host "Published: $publishedDir"

if (-not $SkipZip) {
    Write-Host "[7/7] Compressing portable zip..."
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $zipPath = $publishedDir + '.zip'
    if (Test-Path -LiteralPath $zipPath) { Remove-Item -LiteralPath $zipPath -Force }
    [IO.Compression.ZipFile]::CreateFromDirectory($publishedDir, $zipPath, [IO.Compression.CompressionLevel]::Optimal, $true)
    $zipHash = (Get-FileHash -LiteralPath $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
    Set-Content -LiteralPath ($zipPath + '.sha256') -Value "$zipHash  $(Split-Path -Leaf $zipPath)" -Encoding Ascii
    Write-Host "Zip: $zipPath"
    Write-Host "SHA256: $zipHash"
} else {
    Write-Host "[7/7] Zip skipped."
}

Write-Host "Staging directory kept at: $stageBase"
Write-Output $publishedDir
