#Requires -Version 5.1
<#
.SYNOPSIS
  ADMIN HELPER (unverified here): allow the unprivileged pengpai-smbd.exe helper
  through Windows Firewall on its high port, for the local subnet only.

.DESCRIPTION
  pengpai-smbd.exe needs no administrator rights to listen on a high port, but
  Windows Firewall may still block a phone's inbound connection until a rule
  exists. Run this once, elevated, on the PC that hosts the backup folder.
  It only adds an inbound rule scoped to the program, the port and LocalSubnet
  on Private/Domain profiles; it does not open port 445 or any other program.

  The script's -Check/-WhatIf paths work without elevation. The add/remove
  paths were not executed in the test sandbox (not elevated).

.PARAMETER Program
  Path to pengpai-smbd.exe. Defaults to ..\bin\pengpai-smbd.exe beside this
  script's folder.

.PARAMETER Port
  The high TCP port the backend configures as storage port (1024..65535).

.PARAMETER Remove
  Remove the firewall rule instead of creating it.

.PARAMETER Check
  Show whether the rule exists (read-only; may report unavailable without admin).

.EXAMPLE
  .\allow-smbd-firewall.ps1 -Port 1445            # elevated
  .\allow-smbd-firewall.ps1 -Port 1445 -WhatIf
  .\allow-smbd-firewall.ps1 -Port 1445 -Remove    # elevated
#>
[CmdletBinding(SupportsShouldProcess = $true)]
param(
    [string]$Program = '',
    [Parameter(Mandatory = $true)][ValidateRange(1024, 65535)][int]$Port,
    [switch]$Remove,
    [switch]$Check
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'

$RuleName = 'Pengpai SMB helper (pengpai-smbd.exe)'
if (-not $Program) {
    $Program = Join-Path (Split-Path $PSScriptRoot -Parent) 'bin\pengpai-smbd.exe'
}
$Program = [IO.Path]::GetFullPath($Program)

function Test-IsAdmin {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}
$isAdmin = Test-IsAdmin

if ($Check) {
    Write-Host "Administrator: $isAdmin"
    Write-Host "Program      : $Program (exists: $(Test-Path -LiteralPath $Program -PathType Leaf))"
    Write-Host "Port         : TCP $Port"
    if (-not $isAdmin) {
        Write-Host 'Firewall rule state is unavailable without Administrator rights.'
        exit 0
    }
    $rules = @(Get-NetFirewallRule -DisplayName $RuleName -ErrorAction SilentlyContinue)
    if ($rules.Count -eq 0) {
        Write-Host 'Rule         : absent'
    } else {
        foreach ($rule in $rules) {
            Write-Host "Rule         : present (enabled=$($rule.Enabled), profile=$($rule.Profile))"
        }
    }
    exit 0
}

if ($Remove) {
    if (-not $isAdmin -and -not $WhatIfPreference) { throw 'Removing a firewall rule needs Administrator rights (or use -WhatIf / -Check).' }
    if ($PSCmdlet.ShouldProcess($RuleName, 'Remove inbound firewall rule')) {
        Remove-NetFirewallRule -DisplayName $RuleName -ErrorAction SilentlyContinue
    }
    Write-Host 'Removed (if present).'
    exit 0
}

if (-not $isAdmin -and -not $WhatIfPreference) { throw 'Adding a firewall rule needs Administrator rights. Run elevated, or use -WhatIf / -Check.' }
if (-not (Test-Path -LiteralPath $Program -PathType Leaf) -and -not $WhatIfPreference) {
    throw "Program not found: $Program. Pass -Program <path to pengpai-smbd.exe>."
}

if ($PSCmdlet.ShouldProcess("$RuleName : inbound TCP $Port for '$Program' from LocalSubnet (Private, Domain)", 'Create/replace firewall rule')) {
    Remove-NetFirewallRule -DisplayName $RuleName -ErrorAction SilentlyContinue
    New-NetFirewallRule -DisplayName $RuleName -Direction Inbound -Action Allow -Protocol TCP `
        -LocalPort $Port -Program $Program -RemoteAddress LocalSubnet -Profile Private, Domain `
        -Description 'Allow LAN phones to reach the per-process Pengpai SMB helper on its high port.' | Out-Null
}
Write-Host "Firewall rule '$RuleName' ensured for TCP $Port -> $Program."
Write-Host 'If the phone still cannot connect, confirm the network profile is Private and the phone is on the same LAN.'
