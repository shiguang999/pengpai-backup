#Requires -Version 5.1
<#
.SYNOPSIS
  ADMIN FALLBACK (unverified): serve the phone backup folder through Windows'
  built-in SMB server (LanmanServer) instead of the unprivileged pengpai-smbd.exe.

.DESCRIPTION
  This is NOT the preferred path. The preferred path is pengpai-smbd.exe: a
  per-process, unprivileged, high-port SMB server rooted at one directory.
  Windows' built-in SMB server has no per-process instance and no configurable
  port: it always listens on TCP 445, is machine-wide, and needs Administrator
  rights to create the local account, the share and the firewall rule.

  This script has been syntax-checked and its -Check / -WhatIf modes were run
  without Administrator rights, but its install / uninstall paths have NOT been
  executed here (the test sandbox is not elevated). Review it before use.

  What it changes when run elevated:
    * optionally creates (or, with -Force, resets) a DEDICATED local Windows
      user whose name/password must match the protocol's storage config;
    * grants that user Modify NTFS rights on the storage root only;
    * creates the SMB share "XiaomiStorage" rooted at the storage root;
    * opens inbound TCP 445 in Windows Firewall for the local subnet only;
    * optionally adds an admin netsh portproxy so a high port (default 1445)
      on all interfaces forwards to 127.0.0.1:445. This keeps the high port the
      protocol advertises, but it is global machine configuration and needs
      the IP Helper service.

.PARAMETER StorageConfig
  Path to storage-runtime.json. Supplies user, password, localRoot and port.
  The file is read locally; the password is never printed. accountKey is ignored.

.PARAMETER SharePath
  Override the share root (default: localRoot from -StorageConfig).

.PARAMETER User
  Dedicated local Windows account name (default: pengpai, or user from config).
  Must match [a-z0-9_.-]+ because the protocol's storage config requires it.

.PARAMETER Password
  Password for the account. Overrides the config password. If omitted and no
  config supplies one, the script prompts with Read-Host -AsSecureString.

.PARAMETER ProxyPort
  Optional high port to forward to 127.0.0.1:445 through netsh portproxy.
  Example: -ProxyPort 1445 lets the protocol keep advertising port 1445.
  Without it the phone must be told port 445, which the current protocol
  rejects (it validates 1024..65535), so -ProxyPort is the practical fallback.

.PARAMETER Check
  Read-only status report. Works without Administrator rights (SMB and
  firewall state is reported as unavailable when not elevated).

.PARAMETER Uninstall
  Remove the share, firewall rules and portproxy rule this script created.
  Files are never deleted. Use -RemoveUser to also remove the local account.

.PARAMETER RemoveUser
  With -Uninstall: also remove the dedicated local account.

.PARAMETER Force
  Replace an existing XiaomiStorage share, or take over / reset the password
  of an existing local account not created by this script.

.EXAMPLE
  # Preview without changing anything (works non-elevated):
  .\install-windows-share.ps1 -StorageConfig C:\data\storage-runtime.json -ProxyPort 1445 -WhatIf

.EXAMPLE
  # Run from an elevated PowerShell:
  .\install-windows-share.ps1 -StorageConfig C:\data\storage-runtime.json -ProxyPort 1445

.EXAMPLE
  # Remove everything this script added (keeps backup files):
  .\install-windows-share.ps1 -Uninstall -RemoveUser
#>
[CmdletBinding(SupportsShouldProcess = $true, ConfirmImpact = 'High')]
param(
    [string]$StorageConfig = '',
    [string]$SharePath = '',
    [string]$User = '',
    [System.Security.SecureString]$Password = $null,
    [int]$ProxyPort = 0,
    [switch]$Check,
    [switch]$Uninstall,
    [switch]$RemoveUser,
    [switch]$Force
)

Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'

$ShareName = 'XiaomiStorage'
$AccountDescription = 'Pengpai SMB helper account'
$FirewallRule445 = 'Pengpai XiaomiStorage SMB (TCP 445)'
$FirewallRuleProxyPrefix = 'Pengpai XiaomiStorage SMB proxy (TCP '
$Marker = '<!-- pengpai-install-windows-share -->'

function Test-IsAdmin {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
}

function Read-StorageConfig {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        throw "StorageConfig not found: $Path"
    }
    try {
        return Get-Content -LiteralPath $Path -Raw -Encoding UTF8 | ConvertFrom-Json
    } catch {
        throw "StorageConfig is not valid JSON: $($_.Exception.Message)"
    }
}

function Get-SafeProperty {
    param($Object, [string]$Name)
    if ($null -eq $Object) { return $null }
    $property = $Object.PSObject.Properties[$Name]
    if ($null -eq $property) { return $null }
    return $property.Value
}

# --------------------------------------------------------------------------- #
# Resolve settings
# --------------------------------------------------------------------------- #
$cfg = $null
if ($StorageConfig) {
    $cfg = Read-StorageConfig $StorageConfig
}
$resolvedSharePath = $SharePath
if (-not $resolvedSharePath) { $resolvedSharePath = [string](Get-SafeProperty $cfg 'localRoot') }
$resolvedUser = $User
if (-not $resolvedUser) { $resolvedUser = [string](Get-SafeProperty $cfg 'user') }
if (-not $resolvedUser) { $resolvedUser = 'pengpai' }
$plainPassword = $null
if ($cfg) { $plainPassword = [string](Get-SafeProperty $cfg 'password') }
$configPort = 0
if ($cfg) { $configPort = [int](Get-SafeProperty $cfg 'port') }

$isAdmin = Test-IsAdmin
Write-Host "pengpai built-in SMB fallback  (Administrator: $isAdmin)"
if ($cfg) {
    Write-Host "  config    : $StorageConfig (enabled=$([string](Get-SafeProperty $cfg 'enabled')); advertised port=$configPort)"
}
Write-Host "  share     : \\<this-pc>\$ShareName"
Write-Host "  account   : $resolvedUser"
if ($resolvedSharePath) { Write-Host "  folder    : $resolvedSharePath" }
if ($ProxyPort -gt 0) { Write-Host "  proxy port: TCP $ProxyPort -> 127.0.0.1:445" }
Write-Host ''

# --------------------------------------------------------------------------- #
# -Check: read-only report, allowed without Administrator
# --------------------------------------------------------------------------- #
if ($Check) {
    $server = Get-Service -Name LanmanServer -ErrorAction SilentlyContinue
    $workstation = Get-Service -Name LanmanWorkstation -ErrorAction SilentlyContinue
    Write-Host "LanmanServer      : $(if ($server) { $server.Status } else { 'not found' })"
    Write-Host "LanmanWorkstation : $(if ($workstation) { $workstation.Status } else { 'not found' })"
    if ($resolvedUser) {
        $account = Get-LocalUser -Name $resolvedUser -ErrorAction SilentlyContinue
        if ($account) {
            Write-Host "local account     : $resolvedUser (exists, enabled=$($account.Enabled), description='$($account.Description)')"
        } else {
            Write-Host "local account     : $resolvedUser (not present)"
        }
    }
    if ($resolvedSharePath) {
        $folder = Get-Item -LiteralPath $resolvedSharePath -ErrorAction SilentlyContinue
        if ($folder) {
            $reparse = [bool]($folder.Attributes -band [IO.FileAttributes]::ReparsePoint)
            Write-Host "folder            : $($folder.FullName) (directory=$($folder.PSIsContainer), reparsePoint=$reparse)"
        } else {
            Write-Host "folder            : $resolvedSharePath (missing)"
        }
    }
    if (-not $isAdmin) {
        Write-Host 'SMB share / firewall / portproxy state: unavailable without Administrator rights.'
        Write-Host 'Re-run elevated with -Check for the full report; -WhatIf previews the plan.'
        exit 0
    }
    try {
        $share = Get-SmbShare -Name $ShareName -ErrorAction Stop
        Write-Host "SMB share         : $ShareName -> $($share.Path) (encrypt=$($share.EncryptData), caching=$($share.CachingMode))"
        try {
            Get-SmbShareAccess -Name $ShareName -ErrorAction Stop | ForEach-Object {
                Write-Host "                    access: $($_.AccountName) $($_.AccessControlType) $($_.AccessRight)"
            }
        } catch {
            Write-Host "                    access: unavailable ($($_.Exception.Message))"
        }
    } catch {
        Write-Host "SMB share         : $ShareName not found or unavailable"
    }
    try {
        $fw = Get-NetFirewallRule -DisplayName $FirewallRule445 -ErrorAction SilentlyContinue
        Write-Host "firewall rule 445 : $(if ($fw) { 'present' } else { 'absent' })"
        Get-NetFirewallRule -DisplayName "$FirewallRuleProxyPrefix*" -ErrorAction SilentlyContinue | ForEach-Object {
            Write-Host "firewall proxy    : $($_.DisplayName) ($($_.Enabled))"
        }
    } catch {
        Write-Host "firewall rules    : unavailable ($($_.Exception.Message))"
    }
    try {
        $proxyLines = @(netsh interface portproxy show v4tov4 2>$null)
        $proxyLines | Where-Object { $_ -match '^\s*\S+\s+(\d+)\s+\S+\s+(\d+)\s*$' } | ForEach-Object { Write-Host "portproxy         : $($_.Trim())" }
    } catch {
        Write-Host "portproxy         : unavailable ($($_.Exception.Message))"
    }
    try {
        $smbCfg = Get-SmbServerConfiguration -ErrorAction Stop
        Write-Host "SMB server        : SMB1=$($smbCfg.EnableSMB1Protocol) SMB2=$($smbCfg.EnableSMB2Protocol) signingRequired=$($smbCfg.RequireSecuritySignature) encryptData=$($smbCfg.EncryptData) rejectUnencrypted=$($smbCfg.RejectUnencryptedAccess)"
    } catch {
        Write-Host "SMB server config : unavailable ($($_.Exception.Message))"
    }
    exit 0
}

$whatIf = [bool]$WhatIfPreference

# --------------------------------------------------------------------------- #
# -Uninstall
# --------------------------------------------------------------------------- #
if ($Uninstall) {
    if (-not $isAdmin -and -not $whatIf) {
        throw 'Uninstall needs Administrator rights (run from an elevated PowerShell), or use -WhatIf to preview.'
    }
    if ($PSCmdlet.ShouldProcess("SMB share '$ShareName'", 'Remove share')) {
        Remove-SmbShare -Name $ShareName -Force -ErrorAction SilentlyContinue
    }
    foreach ($rule in @($FirewallRule445)) {
        if ($PSCmdlet.ShouldProcess("firewall rule '$rule'", 'Remove')) {
            Remove-NetFirewallRule -DisplayName $rule -ErrorAction SilentlyContinue
        }
    }
    if ($whatIf -or $isAdmin) {
        try {
            Get-NetFirewallRule -DisplayName "$FirewallRuleProxyPrefix*" -ErrorAction SilentlyContinue | ForEach-Object {
                $name = $_.DisplayName
                if ($PSCmdlet.ShouldProcess("firewall rule '$name'", 'Remove')) {
                    Remove-NetFirewallRule -DisplayName $name -ErrorAction SilentlyContinue
                }
            }
        } catch { }
    }
    $proxyPorts = @()
    if ($ProxyPort -gt 0) { $proxyPorts += $ProxyPort }
    if ($configPort -gt 0 -and $configPort -ne 445) { $proxyPorts += $configPort }
    foreach ($p in ($proxyPorts | Sort-Object -Unique)) {
        if ($PSCmdlet.ShouldProcess("portproxy TCP $p -> 127.0.0.1:445", 'Remove')) {
            & netsh interface portproxy delete v4tov4 listenaddress=0.0.0.0 listenport=$p 2>$null | Out-Null
        }
    }
    if ($RemoveUser) {
        if ($PSCmdlet.ShouldProcess("local user '$resolvedUser'", 'Remove (only if created by this script)')) {
            if ($isAdmin) {
                $account = Get-LocalUser -Name $resolvedUser -ErrorAction SilentlyContinue
                if ($account -and $account.Description -eq $AccountDescription) {
                    Remove-LocalUser -Name $resolvedUser
                } else {
                    Write-Warning "Not removing local user '$resolvedUser': absent or not created by this script (description mismatch)."
                }
            }
        }
    }
    Write-Host 'Uninstall complete. Backup files were not touched.'
    exit 0
}

# --------------------------------------------------------------------------- #
# Install / repair
# --------------------------------------------------------------------------- #
if (-not $isAdmin -and -not $whatIf) {
    throw 'Installing the built-in SMB fallback needs Administrator rights. Run from an elevated PowerShell, or use -WhatIf / -Check.'
}

if (-not $resolvedSharePath) { throw 'No share root: pass -StorageConfig with localRoot or -SharePath.' }
if (-not [IO.Path]::IsPathRooted($resolvedSharePath)) { throw "Share path must be absolute: $resolvedSharePath" }
if ($resolvedUser -notmatch '^[a-z0-9_.-]+$') { throw "User '$resolvedUser' must match [a-z0-9_.-]+ (the protocol's storage rule)." }
if ($ProxyPort -ne 0 -and ($ProxyPort -lt 1024 -or $ProxyPort -gt 65535 -or $ProxyPort -eq 445)) {
    throw 'ProxyPort must be in 1024..65535 and must not be 445.'
}

# Password: explicit SecureString > config > prompt.
$securePassword = $Password
if ($null -eq $securePassword) {
    if ($plainPassword) {
        $securePassword = ConvertTo-SecureString -String $plainPassword -AsPlainText -Force
    } elseif (-not $whatIf) {
        $securePassword = Read-Host -AsSecureString -Prompt "Password for dedicated local account '$resolvedUser'"
    } else {
        Write-Host '(WhatIf: no password supplied; the plan assumes one prompt/config value.)'
    }
}
if ($null -eq $securePassword -and -not $whatIf) { throw 'A password is required.' }

# --- Validate target folder (read-only, safe under -WhatIf) ----------------- #
if (-not $whatIf) {
    if (-not (Test-Path -LiteralPath $resolvedSharePath -PathType Container)) {
        throw "Share root does not exist or is not a directory: $resolvedSharePath"
    }
} else {
    Write-Host "(WhatIf: would verify that '$resolvedSharePath' exists and is a plain directory.)"
}
$folderInfo = Get-Item -LiteralPath $resolvedSharePath -ErrorAction SilentlyContinue
if ($folderInfo) {
    if (-not $folderInfo.PSIsContainer) { throw "Share root is not a directory: $resolvedSharePath" }
    if ($folderInfo.Attributes -band [IO.FileAttributes]::ReparsePoint) {
        throw "Share root is a reparse point (symlink/junction): $resolvedSharePath. Refusing."
    }
}

$principal = if ($env:COMPUTERNAME) { "$env:COMPUTERNAME\$resolvedUser" } else { $resolvedUser }

# --- 1. Built-in SMB server service ---------------------------------------- #
$server = Get-Service -Name LanmanServer -ErrorAction SilentlyContinue
if (-not $server) { throw 'LanmanServer service not found; this Windows edition has no built-in SMB server.' }
if ($server.Status -ne 'Running') {
    if ($PSCmdlet.ShouldProcess('LanmanServer', 'Start service (Automatic)')) {
        Set-Service -Name LanmanServer -StartupType Automatic
        Start-Service -Name LanmanServer
    }
}

# --- 2. Keep SMB2 enabled (built-in server is already capable) ------------- #
if ($isAdmin -or $whatIf) {
    try {
        $smbCfg = Get-SmbServerConfiguration -ErrorAction Stop
        if (-not $smbCfg.EnableSMB2Protocol) {
            if ($PSCmdlet.ShouldProcess('SMB server', 'Enable SMB2 protocol')) {
                Set-SmbServerConfiguration -EnableSMB2Protocol $true -Confirm:$false
            }
        }
        if ($smbCfg.RequireSecuritySignature -or $smbCfg.EncryptData -or $smbCfg.RejectUnencryptedAccess) {
            Write-Warning ("Built-in SMB server currently requires signing/encryption (RequireSecuritySignature={0}, EncryptData={1}, RejectUnencryptedAccess={2}). The phone's SMB client may not support that; this script does not weaken machine-wide SMB security. Adjust with Set-SmbServerConfiguration if the phone cannot connect." -f $smbCfg.RequireSecuritySignature, $smbCfg.EncryptData, $smbCfg.RejectUnencryptedAccess)
        }
    } catch {
        Write-Warning "Could not inspect SMB server configuration: $($_.Exception.Message)"
    }
}

# --- 3. Dedicated local account -------------------------------------------- #
$account = $null
if ($isAdmin) { $account = Get-LocalUser -Name $resolvedUser -ErrorAction SilentlyContinue }
if ($account) {
    if ($account.Description -eq $AccountDescription) {
        if ($Force) {
            if ($PSCmdlet.ShouldProcess("local user '$resolvedUser'", 'Reset password and never-expire settings')) {
                Set-LocalUser -Name $resolvedUser -Password $securePassword
                try { Set-LocalUser -Name $resolvedUser -PasswordNeverExpires $true } catch { }
                Enable-LocalUser -Name $resolvedUser -ErrorAction SilentlyContinue
            }
        } else {
            Write-Host "Local account '$resolvedUser' already exists (created by this script); leaving its password unchanged. Use -Force to reset it to the configured password."
        }
    } else {
        if (-not $Force) {
            throw "Local account '$resolvedUser' already exists and was not created by this script. Re-run with -Force to take it over and set the configured password, or choose another -User."
        }
        if ($PSCmdlet.ShouldProcess("existing local user '$resolvedUser'", 'Take over: set password, never expires')) {
            Set-LocalUser -Name $resolvedUser -Password $securePassword
            try { Set-LocalUser -Name $resolvedUser -PasswordNeverExpires $true } catch { }
            try { Set-LocalUser -Name $resolvedUser -Description $AccountDescription } catch { }
        }
    }
} else {
    if ($PSCmdlet.ShouldProcess("local user '$resolvedUser'", 'Create dedicated local account (password never expires, may not change password)')) {
        New-LocalUser -Name $resolvedUser -Password $securePassword -FullName 'Pengpai backup SMB' `
            -Description $AccountDescription -PasswordNeverExpires -AccountNeverExpires -UserMayNotChangePassword | Out-Null
    }
}
Write-Host "Account: $principal (dedicated; adding it to no privileged group)."

# --- 4. NTFS: Modify on the storage root only ------------------------------ #
if ($whatIf) {
    Write-Host "(WhatIf: would grant NTFS Modify to '$principal' on '$resolvedSharePath' and inherit below it.)"
} else {
    $acl = Get-Acl -LiteralPath $resolvedSharePath
    $rule = New-Object System.Security.AccessControl.FileSystemAccessRule(
        $principal, 'Modify', 'ContainerInherit,ObjectInherit', 'None', 'Allow')
    $acl.AddAccessRule($rule)
    if ($PSCmdlet.ShouldProcess($resolvedSharePath, "Grant NTFS Modify to $principal")) {
        Set-Acl -LiteralPath $resolvedSharePath -AclObject $acl
    }
}

# --- 5. Share --------------------------------------------------------------- #
$existing = $null
try { $existing = Get-SmbShare -Name $ShareName -ErrorAction SilentlyContinue } catch { }
if ($existing) {
    if ($existing.Path -ne $resolvedSharePath) {
        if (-not $Force) {
            throw "SMB share '$ShareName' already exists pointing at '$($existing.Path)'. Re-run with -Force to replace it."
        }
        if ($PSCmdlet.ShouldProcess("SMB share '$ShareName'", 'Remove existing share in order to replace it')) {
            Remove-SmbShare -Name $ShareName -Force
            $existing = $null
        }
    }
}
if (-not $existing) {
    if ($PSCmdlet.ShouldProcess("SMB share '$ShareName' -> '$resolvedSharePath'", "Create share with FullAccess for $principal (encryption not required)")) {
        New-SmbShare -Name $ShareName -Path $resolvedSharePath -FullAccess $principal `
            -Description 'Pengpai (pengpai.yueqihe) private Xiaomi phone backup storage' `
            -FolderEnumerationMode AccessBased -CachingMode None -EncryptData:$false | Out-Null
    }
} else {
    # Repair share ACL to the single dedicated account.
    if ($PSCmdlet.ShouldProcess("SMB share '$ShareName'", "Ensure FullAccess for $principal and remove other access entries")) {
        try {
            $others = @(Get-SmbShareAccess -Name $ShareName -ErrorAction Stop | Where-Object { $_.AccountName -ne $principal })
            foreach ($entry in $others) {
                Revoke-SmbShareAccess -Name $ShareName -AccountName $entry.AccountName -Force -ErrorAction SilentlyContinue | Out-Null
            }
        } catch { }
        Grant-SmbShareAccess -Name $ShareName -AccountName $principal -AccessRight Full -Force | Out-Null
    }
}

# --- 6. Firewall: LAN only ------------------------------------------------- #
if ($whatIf) {
    Write-Host "(WhatIf: would open inbound TCP 445 from LocalSubnet on Private,Domain profiles.)"
} else {
    if ($PSCmdlet.ShouldProcess($FirewallRule445, 'Create inbound firewall rule TCP 445 from LocalSubnet')) {
        Remove-NetFirewallRule -DisplayName $FirewallRule445 -ErrorAction SilentlyContinue
        New-NetFirewallRule -DisplayName $FirewallRule445 -Direction Inbound -Action Allow -Protocol TCP `
            -LocalPort 445 -RemoteAddress LocalSubnet -Profile Private, Domain `
            -Description 'Allow the phone to reach the XiaomiStorage SMB share; LAN only.' | Out-Null
    }
}

# --- 7. Optional high-port proxy (netsh portproxy, machine-wide) ----------- #
if ($ProxyPort -gt 0) {
    $fwProxy = "$FirewallRuleProxyPrefix$ProxyPort)"
    if ($whatIf) {
        Write-Host "(WhatIf: would add netsh portproxy 0.0.0.0:$ProxyPort -> 127.0.0.1:445, ensure iphlpsvc, open TCP $ProxyPort from LocalSubnet.)"
    } else {
        if ($PSCmdlet.ShouldProcess("portproxy 0.0.0.0:$ProxyPort -> 127.0.0.1:445", 'Add (machine-wide netsh rule)')) {
            $svc = Get-Service -Name iphlpsvc -ErrorAction SilentlyContinue
            if ($svc -and $svc.Status -ne 'Running') {
                Set-Service -Name iphlpsvc -StartupType Automatic
                Start-Service -Name iphlpsvc
            }
            & netsh interface portproxy delete v4tov4 listenaddress=0.0.0.0 listenport=$ProxyPort 2>$null | Out-Null
            & netsh interface portproxy add v4tov4 listenaddress=0.0.0.0 listenport=$ProxyPort connectaddress=127.0.0.1 connectport=445 | Out-Null
            if ($LASTEXITCODE -ne 0) { throw "netsh portproxy add failed with exit code $LASTEXITCODE" }
        }
        if ($PSCmdlet.ShouldProcess($fwProxy, "Create inbound firewall rule TCP $ProxyPort from LocalSubnet")) {
            Remove-NetFirewallRule -DisplayName $fwProxy -ErrorAction SilentlyContinue
            New-NetFirewallRule -DisplayName $fwProxy -Direction Inbound -Action Allow -Protocol TCP `
                -LocalPort $ProxyPort -RemoteAddress LocalSubnet -Profile Private, Domain `
                -Description 'Allow the phone to reach the XiaomiStorage high-port SMB proxy; LAN only.' | Out-Null
        }
    }
}

# --- 8. Summary ------------------------------------------------------------- #
if ($whatIf) {
    Write-Host ''
    Write-Host 'WhatIf preview complete; nothing was changed.'
    exit 0
}
Write-Host ''
Write-Host 'Built-in SMB fallback installed.'
Write-Host "  Phone connects to : \\<this-pc>:$ProxyPort\$ShareName" + $(if ($ProxyPort -gt 0) { " (via portproxy -> 445)" } else { ' (port 445 directly)' })
Write-Host "  Protocol config   : advertised port must be $(if ($ProxyPort -gt 0) { $ProxyPort } else { 445 }); user '$resolvedUser'; share '$ShareName'; directory '$([IO.Path]::GetFileName($resolvedSharePath))'."
if ($ProxyPort -gt 0) {
    Write-Host '  NOTE: the unprivileged pengpai-smbd.exe helper must NOT be started in this mode (both would claim the advertised port / serve the same share).'
    Write-Host '  NOTE: netsh portproxy is machine-wide and must be removed with -Uninstall.'
} else {
    Write-Host '  NOTE: the current protocol requires 1024 <= port <= 65535 and will reject port 445; use -ProxyPort 1445 or relax that check.'
}
Write-Host '  The phone was not tested by this script. If it cannot connect, check the network profile is Private and that the phone is on the same LAN.'
