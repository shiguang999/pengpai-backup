<#
.SYNOPSIS
  Optional downloader for upstream libimobiledevice Windows command-line tools.

.DESCRIPTION
  Pengpai does not redistribute Apple's drivers or third-party libimobiledevice builds.
  This script downloads a pinned, community-maintained Windows x64 build of the upstream
  libimobiledevice tools into the ignored repo directory apple-kit\bin, verifies the exact
  SHA-256 published in that GitHub release, and makes it available to build\build.ps1.

  The Apple Mobile Device USB driver / Apple Mobile Device Service is still required
  separately (for example from Apple Devices / iTunes). Without it idevice_id reports
  "Unable to retrieve device list". Review upstream licenses/source before redistribution.
#>
[CmdletBinding()]
param(
    [string]$DestDir = '',
    [string]$CacheDir = '',
    [switch]$Force
)

$ErrorActionPreference = 'Stop'
$scriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
if (-not $DestDir) { $DestDir = Join-Path $scriptDir '..\apple-kit\bin' }
if (-not $CacheDir) { $CacheDir = Join-Path $scriptDir '..\work\apple-tools-cache' }
$release = 'v20261220'
$url = 'https://github.com/chrstph-gg/libimobiledevice-suite/releases/download/v20261220/libimobile-suite-latest_w64.zip'
$expected = '98acd667f5e02b3b9791f0272f5c7ece84647d555c7003f1e2061152cf3245d9'
$cacheFull = [IO.Path]::GetFullPath($CacheDir)
$destFull = [IO.Path]::GetFullPath($DestDir)
New-Item -ItemType Directory -Force -Path $cacheFull, $destFull | Out-Null
$zip = Join-Path $cacheFull ("libimobile-suite-$release-w64.zip")

if ($Force -or -not (Test-Path -LiteralPath $zip)) {
    Write-Host "Downloading pinned upstream libimobiledevice suite $release ..."
    $old = $ProgressPreference
    $ProgressPreference = 'SilentlyContinue'
    try {
        [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
        Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $zip
    } finally {
        $ProgressPreference = $old
    }
}
$actual = (Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash.ToLowerInvariant()
if ($actual -ne $expected) {
    Remove-Item -LiteralPath $zip -Force -ErrorAction SilentlyContinue
    throw "SHA-256 mismatch for downloaded suite. expected=$expected actual=$actual; deleted cache."
}
$extract = Join-Path $cacheFull 'extracted'
if (Test-Path -LiteralPath $extract) { Remove-Item -LiteralPath $extract -Recurse -Force }
Expand-Archive -LiteralPath $zip -DestinationPath $extract -Force
foreach ($required in 'idevice_id.exe', 'ideviceinfo.exe', 'idevicebackup2.exe') {
    if (-not (Test-Path -LiteralPath (Join-Path $extract $required))) {
        throw "Pinned archive is missing required tool: $required"
    }
}
Copy-Item -Path (Join-Path $extract '*') -Destination $destFull -Recurse -Force
Write-Host "Installed libimobiledevice tools to: $destFull"
Write-Host "Pinned release: $release"
Write-Host "Verified archive SHA-256: $actual"
Write-Host 'Note: install Apple Mobile Device Support/driver separately; this script installs no driver.'
