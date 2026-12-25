<#
Test-PengpaiDiscovery.ps1 - READ-ONLY diagnostics for Pengpai phone discovery.

Run on the Windows machine that runs Pengpai (for example Windows Server 2022),
from an elevated Windows PowerShell 5.1 window and, ideally, as the SAME user
account that launched the app:

    powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\Test-PengpaiDiscovery.ps1 -PhoneIP 192.168.1.50

The script changes no firewall rules, services, adapters or app files. It reads
adapters/routes/listeners/firewall/app logs and sends one harmless local mDNS
query to the app's advertised address. -ReportPath writes a transcript only.

Options:
  -DataDir   Pengpai data dir. Default: $env:LOCALAPPDATA\Pengpai
  -AppDir    Install dir containing pengpai-win.exe, pengpai-smbd.exe, runtime\python.exe
  -PhoneIP   IPv4 address of the phone as shown in its WiFi details (optional but useful)
  -KcpPort   KCP UDP port (default 49520)
  -ReportPath  Save the report to a text file

This file is ASCII-only so it runs in Windows PowerShell 5.1 without encoding setup.
#>
[CmdletBinding()]
param(
    [string]$DataDir = (Join-Path $env:LOCALAPPDATA 'Pengpai'),
    [string]$AppDir = '',
    [string]$PhoneIP = '',
    [int]$KcpPort = 49520,
    [string]$ReportPath = ''
)

$ErrorActionPreference = 'Continue'
$warnings = New-Object System.Collections.Generic.List[string]
function Add-Warn([string]$text) { $warnings.Add($text) | Out-Null; Write-Output ("  [WARN] " + $text) }
function Write-Head([string]$text) { Write-Output ''; Write-Output ("==== " + $text + " ====") }
function Write-Sub([string]$text) { Write-Output ("-- " + $text) }

if ($ReportPath) {
    try { Start-Transcript -Path $ReportPath -Force | Out-Null } catch { Write-Output ("Could not start transcript: " + $_.Exception.Message) }
}

try {
    Write-Head 'Context'
    Write-Output ("Time          : " + (Get-Date -Format 'yyyy-MM-dd HH:mm:ss zzz'))
    Write-Output ("User          : " + [System.Security.Principal.WindowsIdentity]::GetCurrent().Name)
    Write-Output ("DataDir       : " + $DataDir)
    $principal = New-Object System.Security.Principal.WindowsPrincipal([System.Security.Principal.WindowsIdentity]::GetCurrent())
    $isAdmin = $principal.IsInRole([System.Security.Principal.WindowsBuiltInRole]::Administrator)
    Write-Output ("Elevated      : " + $isAdmin)
    if (-not $isAdmin) { Add-Warn 'Not elevated: firewall rules, all-process listeners and CIM process details may be incomplete. Re-run as Administrator.' }
    try {
        $os = Get-CimInstance Win32_OperatingSystem -ErrorAction Stop
        Write-Output ("OS            : " + $os.Caption + " " + $os.Version + " build " + $os.BuildNumber)
    } catch { Write-Output ("OS            : unavailable (" + $_.Exception.Message + ")") }
    if (-not (Test-Path -LiteralPath $DataDir)) { Add-Warn ("DataDir does not exist for this account: " + $DataDir + " (wrong launching account, or app never started here)") }

    Write-Head 'Pengpai processes (owner = launching account)'
    $appProcs = @()
    try {
        $appProcs = @(Get-CimInstance Win32_Process -Filter "Name LIKE 'pengpai%' OR Name = 'python.exe'" -ErrorAction Stop | Where-Object {
            $_.Name -like 'pengpai*' -or ($_.ExecutablePath -and $_.ExecutablePath -match '\\runtime\\python\.exe$')
        })
    } catch { Add-Warn ("Could not enumerate Win32_Process: " + $_.Exception.Message) }
    if ($appProcs.Count -eq 0) {
        Write-Output '  No pengpai-win / pengpai-desktop / pengpai-smbd / bundled python process found.'
        Add-Warn 'No Pengpai process is running for any account visible to this shell.'
    }
    foreach ($p in $appProcs) {
        $owner = ''
        try { $o = Invoke-CimMethod -InputObject $p -MethodName GetOwner -ErrorAction Stop; $owner = $o.Domain + '\' + $o.User } catch { $owner = '?' }
        Write-Output ("  PID {0,-6} {1,-20} owner={2} path={3}" -f $p.ProcessId, $p.Name, $owner, $p.ExecutablePath)
        Write-Output ("      cmd: " + $p.CommandLine)
    }
    if (-not $AppDir) {
        $win = $appProcs | Where-Object { $_.Name -ieq 'pengpai-win.exe' } | Select-Object -First 1
        if ($win -and $win.ExecutablePath) { $AppDir = Split-Path -Parent $win.ExecutablePath }
        elseif ($appProcs | Where-Object { $_.ExecutablePath -like '*\pengpai-desktop.exe' }) {
            $desk = $appProcs | Where-Object { $_.ExecutablePath -like '*\pengpai-desktop.exe' } | Select-Object -First 1
            $AppDir = Split-Path -Parent $desk.ExecutablePath
        }
    }
    Write-Output ("AppDir        : " + $(if ($AppDir) { $AppDir } else { '<not determined; pass -AppDir>' }))
    if ($AppDir) {
        foreach ($exe in @('pengpai-smbd.exe', 'runtime\python.exe')) {
            $full = Join-Path $AppDir $exe
            Write-Output ("  Exists {0,-22} : {1}" -f $exe, (Test-Path -LiteralPath $full))
        }
    }

    Write-Head 'Network adapters (including hidden)'
    $adapters = @()
    try {
        $adapters = @(Get-NetAdapter -IncludeHidden -ErrorAction Stop)
        $adapters | Select-Object ifIndex, Name, InterfaceDescription, Status, MediaType, PhysicalMediaType, LinkSpeed, MacAddress |
            Format-Table -AutoSize | Out-String -Width 240 | Write-Output
    } catch { Add-Warn ("Get-NetAdapter failed: " + $_.Exception.Message) }
    $ipRows = @()
    try {
        $ipRows = @(Get-NetIPAddress -AddressFamily IPv4 -ErrorAction Stop | Sort-Object InterfaceIndex, IPAddress)
        $ipRows | Select-Object InterfaceIndex, InterfaceAlias, IPAddress, PrefixLength, PrefixOrigin, SuffixOrigin, AddressState, PolicyStore |
            Format-Table -AutoSize | Out-String -Width 240 | Write-Output
    } catch { Add-Warn ("Get-NetIPAddress failed: " + $_.Exception.Message) }
    try {
        Write-Sub 'IPv4 interface metrics / DHCP'
        Get-NetIPInterface -AddressFamily IPv4 -ErrorAction Stop | Sort-Object InterfaceIndex |
            Select-Object ifIndex, InterfaceAlias, ConnectionState, Dhcp, InterfaceMetric, NlMtu, Forwarding |
            Format-Table -AutoSize | Out-String -Width 200 | Write-Output
    } catch { Write-Output ("  Get-NetIPInterface unavailable: " + $_.Exception.Message) }
    try {
        Write-Sub 'Connection profiles (Domain/Private/Public)'
        Get-NetConnectionProfile -ErrorAction Stop | Select-Object InterfaceIndex, InterfaceAlias, Name, NetworkCategory, IPv4Connectivity, IPv6Connectivity |
            Format-Table -AutoSize | Out-String -Width 200 | Write-Output
    } catch { Write-Output ("  Get-NetConnectionProfile unavailable: " + $_.Exception.Message) }
    try {
        Write-Sub 'IPv4 routes (look for 0.0.0.0/0 and the on-link subnet)'
        Get-NetRoute -AddressFamily IPv4 -ErrorAction Stop | Sort-Object DestinationPrefix, RouteMetric, InterfaceMetric |
            Select-Object DestinationPrefix, NextHop, InterfaceIndex, InterfaceAlias, RouteMetric, InterfaceMetric, Publish, State |
            Format-Table -AutoSize | Out-String -Width 220 | Write-Output
    } catch { Add-Warn ("Get-NetRoute failed: " + $_.Exception.Message) }

    # Preferred unicast IPv4 addresses currently on this machine (no loopback/link-local).
    $upIfIndexes = @($adapters | Where-Object { $_.Status -eq 'Up' } | ForEach-Object { [int]$_.ifIndex })
    $preferred = @($ipRows | Where-Object {
        $_.AddressState -eq 'Preferred' -and $_.IPAddress -notlike '127.*' -and $_.IPAddress -notlike '169.254.*' -and
        ($upIfIndexes.Count -eq 0 -or $upIfIndexes -contains [int]$_.InterfaceIndex)
    })
    if ($preferred.Count -eq 0) {
        $preferred = @($ipRows | Where-Object { $_.AddressState -eq 'Preferred' -and $_.IPAddress -notlike '127.*' -and $_.IPAddress -notlike '169.254.*' })
    }
    Write-Sub 'Current preferred IPv4 addresses'
    if ($preferred.Count) { $preferred | ForEach-Object { Write-Output ("  " + $_.IPAddress + "/" + $_.PrefixLength + "  ifIndex=" + $_.InterfaceIndex + "  " + $_.InterfaceAlias) } }
    else { Write-Output '  (none)'; Add-Warn 'No usable preferred IPv4 address found.' }

    # Reproduce ui_bridge.local_address(): UDP connect to 8.8.8.8:53 only performs a route lookup.
    Write-Sub 'What the app route probe would choose (same method as ui_bridge.local_address)'
    $routeAddr = $null
    try {
        $probe = [System.Net.Sockets.UdpClient]::new([System.Net.Sockets.AddressFamily]::InterNetwork)
        try {
            $probe.Connect('8.8.8.8', 53)
            $routeAddr = $probe.Client.LocalEndPoint.Address.IPAddressToString
        } finally { $probe.Close() }
        if ($routeAddr -and $routeAddr -notlike '127.*' -and $routeAddr -notlike '169.254.*') {
            Write-Output ("  Route-selected source IPv4 (8.8.8.8 probe): " + $routeAddr)
        } else {
            Write-Output ("  Route-selected source IPv4: " + $routeAddr + " (unusable; app falls back to hostname resolution)")
            $routeAddr = $null
        }
    } catch {
        Write-Output ("  8.8.8.8 route probe failed: " + $_.Exception.Message + " (app falls back to resolving its own hostname)")
    }
    try {
        $resolved = @([System.Net.Dns]::GetHostAddresses([System.Net.Dns]::GetHostName()) | Where-Object { $_.AddressFamily -eq [System.Net.Sockets.AddressFamily]::InterNetwork } | ForEach-Object { $_.IPAddressToString })
        Write-Output ("  Hostname " + [System.Net.Dns]::GetHostName() + " resolves to: " + ($resolved -join ', '))
        if (-not $routeAddr) { $routeAddr = $resolved | Where-Object { $_ -notlike '127.*' -and $_ -notlike '169.254.*' } | Select-Object -First 1 }
    } catch { Write-Output ("  Hostname resolution failed: " + $_.Exception.Message) }
    if ($routeAddr) {
        $match = $preferred | Where-Object { $_.IPAddress -eq $routeAddr }
        if ($match) {
            $desc = ($adapters | Where-Object { $_.ifIndex -eq $match.InterfaceIndex } | Select-Object -First 1)
            Write-Output ("  This address belongs to: ifIndex=" + $match.InterfaceIndex + " " + $match.InterfaceAlias + " " + $(if ($desc) { "(" + $desc.InterfaceDescription + ", " + $desc.MediaType + ")" } else { '' }))
            Write-Output '  If that is NOT the Ethernet adapter the phone should reach, the app advertises the wrong NIC.'
        } else { Add-Warn ("Route-selected address " + $routeAddr + " is not a current preferred IPv4 address.") }
    } else { Add-Warn 'The app would likely fail with network_unavailable: no usable route/hostname IPv4.' }

    if ($PhoneIP) {
        Write-Sub ("Phone IPv4 analysis: " + $PhoneIP)
        try {
            $phoneAddr = [System.Net.IPAddress]::Parse($PhoneIP)
            $phoneBytes = $phoneAddr.GetAddressBytes()
            $sameSubnet = @()
            foreach ($row in $preferred) {
                $ipBytes = ([System.Net.IPAddress]::Parse($row.IPAddress)).GetAddressBytes()
                $prefix = [int]$row.PrefixLength
                $same = $true
                for ($i = 0; $i -lt 4; $i++) {
                    $bits = [Math]::Max(0, [Math]::Min(8, $prefix - 8 * $i))
                    if ($bits -eq 0) { continue }
                    $mask = (0xFF -shl (8 - $bits)) -band 0xFF
                    if (($ipBytes[$i] -band $mask) -ne ($phoneBytes[$i] -band $mask)) { $same = $false; break }
                }
                if ($same) { $sameSubnet += ($row.IPAddress + "/" + $row.PrefixLength + " on " + $row.InterfaceAlias) }
            }
            if ($sameSubnet.Count) {
                Write-Output ("  Phone is on the same IPv4 subnet as: " + ($sameSubnet -join '; '))
                Write-Output '  L3 routing is not the blocker. If mDNS fails, suspect firewall/AP multicast isolation.'
            } else {
                Add-Warn ("Phone " + $PhoneIP + " is NOT in any server IPv4 subnet. mDNS multicast will not cross; only routed unicast could work (and KCP must be bound to the right NIC).")
            }
            try {
                $fr = @(Find-NetRoute -RemoteIPAddress $PhoneIP -ErrorAction Stop)
                Write-Output '  Find-NetRoute result for phone:'
                $fr | ForEach-Object { Write-Output ("    " + (($_ | Select-Object InterfaceIndex, InterfaceAlias, IPAddress, DestinationPrefix, NextHop, RouteMetric, InterfaceMetric | Format-List | Out-String).Trim() -replace "`r?`n", "`n    ")) }
            } catch { Write-Output ("  Find-NetRoute failed: " + $_.Exception.Message) }
            try {
                $ok = Test-Connection -ComputerName $PhoneIP -Count 2 -Quiet -ErrorAction Stop
                Write-Output ("  ICMP echo from server to phone: " + $(if ($ok) { 'reply received' } else { 'no reply (phone may block ICMP; inconclusive)' }))
            } catch { Write-Output ("  ICMP test unavailable: " + $_.Exception.Message) }
        } catch { Add-Warn ("Invalid -PhoneIP value: " + $PhoneIP) }
    } else {
        Write-Sub 'Phone IPv4 not supplied'
        Write-Output '  Re-run with -PhoneIP <phone WiFi IPv4> to compare subnets and the route.'
    }

    Write-Head 'App runtime and logs'
    $runtimeFile = Join-Path $DataDir 'desktop-runtime.json'
    $runtime = $null
    if (Test-Path -LiteralPath $runtimeFile) {
        try {
            $runtime = Get-Content -LiteralPath $runtimeFile -Raw -ErrorAction Stop | ConvertFrom-Json
            Write-Output ("  desktop-runtime.json: pid=" + $runtime.pid + " port=" + $runtime.port)
        } catch { Add-Warn ("Cannot parse desktop-runtime.json: " + $_.Exception.Message) }
    } else { Write-Output '  desktop-runtime.json not found.' }

    if ($runtime -and $runtime.port) {
        Write-Sub 'Read-only local API snapshot'
        foreach ($path in @('/healthz', '/api/v1/session')) {
            try {
                $api = Invoke-RestMethod -Uri ("http://127.0.0.1:" + $runtime.port + $path) -TimeoutSec 4 -ErrorAction Stop
                if ($path -eq '/healthz') {
                    Write-Output ("  GET /healthz: " + (($api | ConvertTo-Json -Depth 5 -Compress)))
                } else {
                    Write-Output ("  GET /api/v1/session: state=" + $api.state + " running=" + $api.running + " mode=" + $api.mode + " pid=" + $api.pid + " exitCode=" + $api.exitCode + " stopReason=" + $api.stopReason)
                    Write-Output ("    error=" + (($api.error | ConvertTo-Json -Compress)))
                    Write-Output ("    discovery=" + (($api.discovery | ConvertTo-Json -Compress)) + " network=" + (($api.network | ConvertTo-Json -Compress)))
                    Write-Output ("    phone=" + (($api.phone | ConvertTo-Json -Depth 4 -Compress)))
                    if ($api.stderrTail) { Write-Output ("    stderrTail (last 5): " + (($api.stderrTail | Select-Object -Last 5) -join ' | ')) }
                }
            } catch { Write-Output ("  GET " + $path + " failed: " + $_.Exception.Message) }
        }
    }

    # Protocol events written by native_udp_server.py (mDNS child stdout is NOT persisted by the bridge).
    $listenerHost = $null; $listenerPort = $KcpPort; $lastListenerStarted = $null; $lastListenerStopped = $null
    $eventsFile = Join-Path $DataDir 'protocol\events.jsonl'
    if (Test-Path -LiteralPath $eventsFile) {
        Write-Sub 'protocol\events.jsonl (last 5000 lines parsed)'
        $evs = @()
        try { $evs = @(Get-Content -LiteralPath $eventsFile -Tail 5000 -Encoding UTF8 -ErrorAction Stop | ForEach-Object { try { $_ | ConvertFrom-Json } catch {} }) } catch { Write-Output ("  read failed: " + $_.Exception.Message) }
        $started = @($evs | Where-Object { $_.event -eq 'listener_started' })
        $stopped = @($evs | Where-Object { $_.event -eq 'listener_stopped' })
        if ($started.Count) {
            $lastListenerStarted = $started[-1]
            $listenerHost = [string]$lastListenerStarted.host
            if ($lastListenerStarted.port) { $listenerPort = [int]$lastListenerStarted.port }
            Write-Output ("  last listener_started : time=" + [DateTimeOffset]::FromUnixTimeSeconds([long]$lastListenerStarted.time_unix).ToLocalTime().ToString('yyyy-MM-dd HH:mm:ss') + " host=" + $lastListenerStarted.host + " port=" + $lastListenerStarted.port + " interfaces=" + $lastListenerStarted.interfaces)
            if ([int]$lastListenerStarted.interfaces -le 1) { Write-Output '    NOTE: interfaces=1 means KCP bound one address only. Multi-NIC is NOT active in this run.' }
        } else { Add-Warn 'No listener_started event in the tail of events.jsonl.' }
        if ($stopped.Count) {
            $lastListenerStopped = $stopped[-1]
            Write-Output ("  last listener_stopped : time=" + [DateTimeOffset]::FromUnixTimeSeconds([long]$lastListenerStopped.time_unix).ToLocalTime().ToString('yyyy-MM-dd HH:mm:ss') + " remaining_peers=" + $lastListenerStopped.remaining_peers)
            Write-Output '    A listener_stopped is expected only on deliberate app stop/exit. If it is later than the last app start, the protocol had stopped.'
        }
        $interesting = @('peer_started','peer_expired','protocol_rejected','session_init_rejected','transport_closed','dfs_configuration_rejected','listener_started','listener_stopped')
        $recent = @($evs | Where-Object { $interesting -contains $_.event } | Select-Object -Last 12)
        if ($recent.Count) {
            Write-Output '  recent lifecycle/peer events:'
            foreach ($e in $recent) {
                $when = if ($e.time_unix) { [DateTimeOffset]::FromUnixTimeSeconds([long]$e.time_unix).ToLocalTime().ToString('HH:mm:ss') } else { '?' }
                Write-Output ("    " + $when + "  " + (($e | ConvertTo-Json -Compress -Depth 3)))
            }
        }
        if ($evs.Count -ge 4999) { Add-Warn 'events.jsonl had at least 5000 lines; summary uses the tail only.' }
        if (-not $listenerHost) { $listenerHost = $routeAddr }
        if ($listenerHost -and -not ($preferred | Where-Object { $_.IPAddress -eq $listenerHost })) {
            Add-Warn ("App advertised/listening on " + $listenerHost + " but no current preferred IPv4 adapter has that address. mDNS/KCP are bound to a stale or wrong NIC.")
        }
    } else { Add-Warn ("Missing " + $eventsFile + " - app not started yet for this account or logs were cleared.") }

    $statusFile = Join-Path $DataDir 'protocol\connection-status.json'
    if (Test-Path -LiteralPath $statusFile) {
        Write-Sub 'protocol\connection-status.json'
        try {
            $st = Get-Content -LiteralPath $statusFile -Raw -Encoding UTF8 | ConvertFrom-Json
            Write-Output ("  pid=" + $st.pid + " updatedAt=" + [DateTimeOffset]::FromUnixTimeSeconds([long]$st.updatedAt).ToLocalTime().ToString('yyyy-MM-dd HH:mm:ss') + " state=" + $st.state + " authenticated=" + $st.authenticated + " hosts=" + (@($st.hosts) -join ',') + " devices=" + (@($st.devices).Count))
            Write-Output ("  diagnostics=" + ($st.diagnostics | ConvertTo-Json -Compress))
            Write-Output '  This is the native listener''s last snapshot; it can remain on disk after the protocol exits. Cross-check API state.'
        } catch { Add-Warn ("Cannot parse connection-status.json: " + $_.Exception.Message) }
    }

    $logFile = Join-Path $DataDir 'pengpai-win.log'
    if (Test-Path -LiteralPath $logFile) {
        Write-Sub 'pengpai-win.log (last 800 lines, protocol/SMB/restart only)'
        try {
            $tail = Get-Content -LiteralPath $logFile -Tail 800 -Encoding UTF8 -ErrorAction Stop
            $picked = @($tail | Where-Object { $_ -match 'protocol: started|protocol: process exited|protocol event=(authorized|published|error|closed|expired|publication_retry)|bridge stderr|protocol warning|protocol warning:|protocol event=network|smb:|self-check smb|backup root changed|restart signal|desktop restart|shutdown complete|protocol: process exited|protocol stdout|protocol stderr' })
            if ($picked.Count) { $picked | Select-Object -Last 35 | ForEach-Object { Write-Output ("  " + $_) } }
            else { Write-Output '  No protocol/SMB lifecycle lines in the tail. Older events may be above the last 800 lines.' }
            $lastStarted = @($tail | Where-Object { $_ -match 'protocol: started' } | Select-Object -Last 1)
            $lastExited = @($tail | Where-Object { $_ -match 'protocol: process exited' } | Select-Object -Last 1)
            if ($lastStarted.Count) { Write-Output ("  LAST protocol start : " + $lastStarted[0]) } else { Write-Output '  No protocol: started line in the last 800 log lines.' }
            if ($lastExited.Count) {
                Write-Output ("  LAST protocol exit  : " + $lastExited[0])
                Write-Output '    If this exit has code=1 / error network_error and is AFTER the last start with no newer start, auto-recovery did NOT happen.'
            }
        } catch { Add-Warn ("Cannot read backend log: " + $_.Exception.Message) }
    } else { Add-Warn ("Missing " + $logFile + " - wrong launching account or app never started.") }

    $smbLog = Join-Path $DataDir 'smb.log'
    if (Test-Path -LiteralPath $smbLog) {
        Write-Sub 'smb.log (last 8 lines; helper timestamps are UTC)'
        try { Get-Content -LiteralPath $smbLog -Tail 8 -Encoding UTF8 -ErrorAction Stop | ForEach-Object { Write-Output ("  " + $_) } } catch { Write-Output ("  read failed: " + $_.Exception.Message) }
        $lastServing = @(Get-Content -LiteralPath $smbLog -Tail 200 -Encoding UTF8 | Where-Object { $_ -match 'serving //' } | Select-Object -Last 1)
        if ($lastServing.Count) { Write-Output ("  LAST serving line: " + $lastServing[0]) }
    } else { Write-Output '  smb.log not found (SMB helper has not run for this account or never got far enough to write it).' }

    Write-Head 'Listeners / owning processes'
    $listenerAddrsUdp = @()
    $udpReadable = $true
    foreach ($port in @(5353, $listenerPort, $KcpPort) | Select-Object -Unique) {
        try {
            $eps = @(Get-NetUDPEndpoint -LocalPort $port -ErrorAction Stop)
            if ($eps.Count -eq 0) { Write-Output ("  UDP " + $port + " : NOT listening") }
            foreach ($ep in $eps) {
                $proc = Get-Process -Id $ep.OwningProcess -ErrorAction SilentlyContinue
                $path = if ($proc) { $proc.Path } else { '' }
                Write-Output ("  UDP " + $ep.LocalAddress + ":" + $ep.LocalPort + " pid=" + $ep.OwningProcess + " " + $(if ($proc) { $proc.ProcessName } else { '?' }) + " " + $path)
                if ($port -eq 5353) { $listenerAddrsUdp += $ep }
            }
        } catch {
            Write-Output ("  UDP " + $port + " query failed: " + $_.Exception.Message + " (inconclusive; re-run elevated)")
            if ($_.Exception.Message -match 'Access|denied|\u62d2\u7edd') { $udpReadable = $false }
        }
    }
    $tcpReadable = $true
    try {
        $tcp = @(Get-NetTCPConnection -LocalPort 1445 -State Listen -ErrorAction Stop)
        if ($tcp.Count -eq 0) { Write-Output '  TCP 1445 (SMB helper): NOT listening'; Add-Warn 'SMB helper is not listening on TCP 1445 (phone backup writes / DFS storage will fail; mDNS discovery is separate).' }
        foreach ($c in $tcp) {
            $proc = Get-Process -Id $c.OwningProcess -ErrorAction SilentlyContinue
            Write-Output ("  TCP " + $c.LocalAddress + ":" + $c.LocalPort + " pid=" + $c.OwningProcess + " " + $(if ($proc) { $proc.ProcessName } else { '?' }) + " " + $(if ($proc) { $proc.Path } else { '' }))
        }
    } catch {
        Write-Output ("  TCP 1445 query failed: " + $_.Exception.Message + " (inconclusive; re-run elevated)")
        if ($_.Exception.Message -match 'Access|denied|\u62d2\u7edd') { $tcpReadable = $false }
    }
    if ($listenerAddrsUdp.Count) {
        foreach ($ep in $listenerAddrsUdp) {
            $proc = Get-Process -Id $ep.OwningProcess -ErrorAction SilentlyContinue
            if ($proc -and $proc.Path -and $AppDir -and ($proc.Path -notlike (Join-Path $AppDir '*'))) { Add-Warn ("UDP 5353 is owned by " + $proc.Path + " which is NOT under AppDir " + $AppDir + " (unexpected mDNS owner).") }
        }
    } elseif ($udpReadable) { Add-Warn 'Nothing is listening on UDP 5353: the app mDNS advertiser is not running.' }
    else { Write-Output '  UDP 5353 listener presence could not be read without elevation.' }

    Write-Head 'Windows Firewall (effective policy and Pengpai rules)'
    try {
        foreach ($svc in @('mpssvc', 'BFE')) {
            $s = Get-Service -Name $svc -ErrorAction SilentlyContinue
            if ($s) { Write-Output ("  Service " + $svc + " : " + $s.Status) }
        }
        Get-NetFirewallProfile -ErrorAction Stop | Select-Object Name, Enabled, DefaultInboundAction, DefaultOutboundAction, AllowInboundRules, AllowLocalFirewallRules, AllowLocalIPsecRules |
            Format-Table -AutoSize | Out-String -Width 200 | Write-Output
    } catch { Add-Warn ("Get-NetFirewallProfile failed: " + $_.Exception.Message) }
    $plan = @(
        @{ Name = 'Pengpai-Phone-SMB-TCP-1445';       Rel = 'pengpai-smbd.exe';      Proto = 'TCP'; Port = '1445'  },
        @{ Name = 'Pengpai-Phone-Python-UDP-49520';   Rel = 'runtime\python.exe';   Proto = 'UDP'; Port = '49520' },
        @{ Name = 'Pengpai-Phone-Python-UDP-5353';    Rel = 'runtime\python.exe';   Proto = 'UDP'; Port = '5353'  }
    )
    $fwReadable = $true
    foreach ($want in $plan) {
        $rule = $null
        $ruleErr = $null
        try { $rule = Get-NetFirewallRule -PolicyStore ActiveStore -Name $want.Name -ErrorAction SilentlyContinue -ErrorVariable ruleErr | Select-Object -First 1 } catch { $ruleErr = $_ }
        if (-not $rule) {
            if ($ruleErr -and (("$ruleErr" -match 'Access|denied|\u62d2\u7edd') -or ($ruleErr.Exception -and $ruleErr.Exception.Message -match 'Access|denied|\u62d2\u7edd'))) {
                $fwReadable = $false
                Write-Output ("  Rule " + $want.Name + " : could not be read without elevation (inconclusive).")
            } else {
                Add-Warn ("Missing effective firewall rule " + $want.Name + " (UDP/TCP Inbound allow for app executable).")
            }
            continue
        }
        $app = $null; $pf = $null
        try { $app = $rule | Get-NetFirewallApplicationFilter -PolicyStore ActiveStore -ErrorAction Stop } catch {}
        try { $pf = $rule | Get-NetFirewallPortFilter -PolicyStore ActiveStore -ErrorAction Stop } catch {}
        $actualPorts = @($pf.LocalPort) -join ','
        Write-Output ("  Rule " + $want.Name + " : Enabled=" + $rule.Enabled + " Direction=" + $rule.Direction + " Action=" + $rule.Action + " Profile=" + $rule.Profile)
        Write-Output ("       Program=" + $(if ($app) { $app.Program } else { '?' }) + "  Protocol=" + $(if ($pf) { $pf.Protocol } else { '?' }) + "  LocalPort=" + $actualPorts + "  RemoteAddress=" + $(if ($pf) { @($pf.RemoteAddress) -join ',' } else { '' }))
        if ([string]$rule.Enabled -notmatch '^(True|1)$') { Add-Warn ("Rule " + $want.Name + " is disabled.") }
        if ([string]$rule.Direction -ne 'Inbound' -or [string]$rule.Action -ne 'Allow') { Add-Warn ("Rule " + $want.Name + " is not Inbound/Allow.") }
        if ([string]$rule.Profile -ne 'Any') { Add-Warn ("Rule " + $want.Name + " applies only to profile '" + $rule.Profile + "', not Any.") }
        if ($actualPorts -notcontains $want.Port -and $actualPorts -notmatch ('(^|,)' + [regex]::Escape($want.Port) + '(,|$)')) { Add-Warn ("Rule " + $want.Name + " local port is '" + $actualPorts + "', expected " + $want.Port + ".") }
        if ($pf -and ([string]$pf.Protocol -ne $want.Proto)) { Add-Warn ("Rule " + $want.Name + " protocol is " + $pf.Protocol + ", expected " + $want.Proto + ".") }
        if ($app -and $app.Program -eq 'Any') { Add-Warn ("Rule " + $want.Name + " allows ANY program, not the installed executable.") }
        if ($app -and $app.Program -and $app.Program -ne 'Any' -and $AppDir) {
            $expected = Join-Path $AppDir $want.Rel
            if ($app.Program -ine $expected) { Add-Warn ("Rule " + $want.Name + " program is " + $app.Program + " but current install expects " + $expected + ". Stale rule: re-run app firewall consent or recreate rules.") }
            elseif (-not (Test-Path -LiteralPath $app.Program)) { Add-Warn ("Rule " + $want.Name + " points to a missing executable: " + $app.Program) }
        }
    }
    Write-Output '  Note: a rule scoped to runtime\python.exe only works while the advertiser/KCP use that exact python.exe.'
    Write-Output '  Group Policy can disable local rules (AllowLocalFirewallRules=False) or override the profile. Check gpresult if rules exist but are ignored.'

    Write-Head 'Local mDNS self-test (NOT a phone-side test)'
    $mdnsTarget = if ($listenerHost) { $listenerHost } else { $routeAddr }
    if (-not $mdnsTarget) { Write-Output '  Skipped: no advertised or route-selected IPv4 address.' }
    else {
        Write-Output ("  Sending one unicast PTR query for _lyra-mdns._udp.local to " + $mdnsTarget + ":5353 ...")
        $udp = $null
        try {
            $udp = [System.Net.Sockets.UdpClient]::new(0, [System.Net.Sockets.AddressFamily]::InterNetwork)
            $udp.Client.ReceiveTimeout = 2500
            $q = New-Object System.Collections.Generic.List[byte]
            $q.AddRange([byte[]]@(0x12,0x34, 0x00,0x00, 0x00,0x01, 0x00,0x00, 0x00,0x00, 0x00,0x00))
            foreach ($label in @('_lyra-mdns', '_udp', 'local')) {
                $q.Add([byte]$label.Length)
                $q.AddRange([System.Text.Encoding]::ASCII.GetBytes($label))
            }
            $q.AddRange([byte[]]@(0x00, 0x00,0x0c, 0x00,0x01))
            $target = [System.Net.IPEndPoint]::new([System.Net.IPAddress]::Parse($mdnsTarget), 5353)
            $null = $udp.Send($q.ToArray(), $q.Count, $target)
            $remote = New-Object System.Net.IPEndPoint([System.Net.IPAddress]::Any, 0)
            $resp = $udp.Receive([ref]$remote)
            $qd = ([int]$resp[4] -shl 8) -bor [int]$resp[5]
            $an = ([int]$resp[6] -shl 8) -bor [int]$resp[7]
            Write-Output ("  Reply from " + $remote.Address + ":" + $remote.Port + ", bytes=" + $resp.Length + ", questions=" + $qd + ", answers=" + $an)
            if ($resp.Length -lt 12 -or $an -lt 1) { Add-Warn 'Advertiser replied but the response has no answers.' }
            else {
                # Minimal DNS wire parser for the record types this advertiser emits.
                function Read-DnsName([byte[]]$Data, [ref]$Offset) {
                    $labels = New-Object System.Collections.Generic.List[string]
                    $pos = [int]$Offset.Value; $end = $pos; $jumped = $false; $guard = 0
                    while ($guard++ -lt 64 -and $pos -lt $Data.Length) {
                        $len = [int]$Data[$pos]
                        if ($len -eq 0) { if (-not $jumped) { $end = $pos + 1 }; break }
                        if (($len -band 0xC0) -eq 0xC0) {
                            if ($pos + 1 -ge $Data.Length) { break }
                            $ptr = (($len -band 0x3F) -shl 8) -bor [int]$Data[$pos + 1]
                            if (-not $jumped) { $end = $pos + 2; $jumped = $true }
                            $pos = $ptr; continue
                        }
                        if ($pos + 1 + $len -gt $Data.Length) { break }
                        $labels.Add([System.Text.Encoding]::ASCII.GetString($Data, $pos + 1, $len)) | Out-Null
                        if (-not $jumped) { $end = $pos + 1 + $len }
                        $pos += 1 + $len
                    }
                    $Offset.Value = $end
                    return ($labels -join '.')
                }
                $off = 12
                for ($i = 0; $i -lt $qd; $i++) {
                    $null = Read-DnsName $resp ([ref]$off)
                    if ($off + 4 -gt $resp.Length) { break }
                    $off += 4
                }
                for ($i = 0; $i -lt $an -and $off + 10 -le $resp.Length; $i++) {
                    $name = Read-DnsName $resp ([ref]$off)
                    if ($off + 10 -gt $resp.Length) { break }
                    $rtype = ([int]$resp[$off] -shl 8) -bor [int]$resp[$off + 1]
                    $rdlen = ([int]$resp[$off + 8] -shl 8) -bor [int]$resp[$off + 9]
                    $rdOff = $off + 10
                    if ($rdOff + $rdlen -gt $resp.Length) { break }
                    $value = ''
                    if ($rtype -eq 1 -and $rdlen -eq 4) { $value = ([System.Net.IPAddress]::new([byte[]]$resp[$rdOff..($rdOff + 3)])).IPAddressToString }
                    elseif ($rtype -eq 12) { $p = $rdOff; $value = Read-DnsName $resp ([ref]$p) }
                    elseif ($rtype -eq 16 -and $rdlen -gt 0) { $tl = [int]$resp[$rdOff]; if ($tl -gt 0 -and $rdOff + 1 + $tl -le $resp.Length) { $value = '<TXT ' + $tl + ' bytes>' } }
                    elseif ($rtype -eq 33 -and $rdlen -ge 6) { $value = 'SRV port=' + ((([int]$resp[$rdOff + 4] -shl 8) -bor [int]$resp[$rdOff + 5])) }
                    Write-Output ("    " + $name + "  type=" + $rtype + "  " + $value)
                    $off = $rdOff + $rdlen
                }
            }
            Write-Output '  This only proves the local advertiser answers on the advertised IP. It cannot prove phone-to-server delivery.'
        } catch {
            Write-Output ("  No valid mDNS reply: " + $_.Exception.Message)
            Add-Warn ('No mDNS reply from ' + $mdnsTarget + ':5353 (advertiser absent, or bound to a different IP).')
        } finally { if ($udp) { $udp.Close() } }
    }

    Write-Head 'Summary of warnings'
    if ($warnings.Count -eq 0) { Write-Output '  No automatic warnings. Still verify from the phone that it has a WiFi IPv4 in the server subnet and can reach the server.' }
    else { $warnings | ForEach-Object { Write-Output ("  * " + $_) } }
    Write-Head 'What this script cannot prove'
    Write-Output '  - Whether WiFi clients are isolated from the wired LAN (AP isolation / guest SSID / VLAN / IGMP snooping).'
    Write-Output '  - Whether the phone actually sends mDNS queries or receives replies. Test from the phone: ping the server IPv4, then use an mDNS browser for _lyra-mdns._udp.local.'
    Write-Output '  - Inbound reachability of UDP 5353 / 49520 from the phone. Use phone-side probes, or an admin packet capture on the server NIC.'
    Write-Output '  - Exact bridge exception behind a generic network_error: current native.6 logs do not include it.'
}
finally {
    if ($ReportPath) { try { Stop-Transcript | Out-Null } catch {} }
}
