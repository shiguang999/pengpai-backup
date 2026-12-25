#Requires -Version 5.1
<#
.SYNOPSIS
  Build pengpai-smbd.exe from the vendored sources (no network needed).

.DESCRIPTION
  Requires Go 1.26 or newer (go.mod says 1.26.0; measured with Go 1.27.5).
  The only external package, golang.org/x/crypto/md4, is vendored, so the
  build works offline with -mod=vendor.

.PARAMETER GoExe
  Path to go.exe. Default: `go` from PATH, else $env:GOROOT\bin\go.exe.
  In this session's scratch environment the toolchain was at
  %TEMP%\pengpai-tools\go\bin\go.exe; pass it explicitly if it is not on PATH.

.PARAMETER Output
  Output executable. Default: .\bin\pengpai-smbd.exe.

.PARAMETER CacheDir
  Directory for Go's build cache. Default: $env:GOCACHE if set, otherwise
  %TEMP%\pengpai-smb-build\gocache (the per-user default is not always
  writable in a sandboxed session).

.EXAMPLE
  .\build.ps1
  .\build.ps1 -GoExe "$env:TEMP\pengpai-tools\go\bin\go.exe"
#>
[CmdletBinding()]
param(
    [string]$GoExe = '',
    [string]$Output = '',
    [string]$CacheDir = ''
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'
$here = $PSScriptRoot
if (-not $GoExe) {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) { $GoExe = $cmd.Source }
    elseif ($env:GOROOT -and (Test-Path (Join-Path $env:GOROOT 'bin\go.exe'))) { $GoExe = Join-Path $env:GOROOT 'bin\go.exe' }
    elseif (Test-Path (Join-Path $env:TEMP 'pengpai-tools\go\bin\go.exe')) { $GoExe = Join-Path $env:TEMP 'pengpai-tools\go\bin\go.exe' }
    else { throw 'Go not found. Install Go >= 1.26 or pass -GoExe <path to go.exe>.' }
}
if (-not (Test-Path -LiteralPath $GoExe -PathType Leaf)) { throw "Go executable not found: $GoExe" }
if (-not $Output) { $Output = Join-Path $here 'bin\pengpai-smbd.exe' }
$outDir = Split-Path $Output -Parent
if (-not (Test-Path $outDir)) { New-Item -ItemType Directory -Force -Path $outDir | Out-Null }

$env:GOTOOLCHAIN = 'local'
# Use a writable build cache and GOPATH even when the per-user locations are
# locked down. With -mod=vendor no module downloads or module cache are needed.
if (-not $CacheDir) { $CacheDir = if ($env:GOCACHE) { $env:GOCACHE } else { Join-Path $env:TEMP 'pengpai-smb-build\gocache' } }
$env:GOCACHE = $CacheDir
if (-not $env:GOPATH) { $env:GOPATH = Join-Path $env:TEMP 'pengpai-smb-build\gopath' }
New-Item -ItemType Directory -Force -Path $env:GOCACHE, $env:GOPATH | Out-Null
$version = & $GoExe version
Write-Host "toolchain: $version"
$buildArgs = @('build', '-mod=vendor', '-trimpath', '-ldflags', '-s -w', '-o', $Output, '.')
Push-Location $here
try {
    & $GoExe @buildArgs
    if ($LASTEXITCODE -ne 0) { throw "go build failed with exit code $LASTEXITCODE" }
} finally {
    Pop-Location
}
$file = Get-Item -LiteralPath $Output
$hash = (Get-FileHash -LiteralPath $Output -Algorithm SHA256).Hash
Write-Host "built: $($file.FullName)  ($($file.Length) bytes)"
Write-Host "sha256: $hash"
