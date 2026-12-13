#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)] [string]$CandidateDirectory,
    [string]$OutputRoot = (Join-Path $env:USERPROFILE 'Documents\UnboundAcceptance'),
    [int]$CleanWaitSeconds = 600,
    [int]$ProfileSeconds = 45,
    [int]$AutoTuneSeconds = 420,
    [string]$CandidateCommit,
    [string]$ArchivePath,
    [ValidateSet('Acceptance', 'DetachedWorker', 'ForcedFailure', 'DnsBaseline', 'StatusWindow')] [string]$SmokeMode = 'Acceptance',
    [ValidateRange(1, 60)] [int]$SmokeSleepSeconds = 3,
    [switch]$SimulateNotificationFailure
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
. (Join-Path $PSScriptRoot 'windows_bundle_check.ps1')
if ($SmokeMode -eq 'Acceptance') {
    $candidate = Assert-WindowsBundle $CandidateDirectory -QA -Commit $CandidateCommit
} else {
$candidatePath = Join-Path $CandidateDirectory 'CANDIDATE.json'
if (-not (Test-Path $candidatePath -PathType Leaf)) { throw "Candidate manifest missing: $candidatePath" }
$candidate = Get-Content $candidatePath -Raw | ConvertFrom-Json
}
if ([string]::IsNullOrWhiteSpace($candidate.version) -or [string]::IsNullOrWhiteSpace($candidate.candidate_commit)) { throw 'Candidate manifest has no release identity.' }
if ($CandidateCommit -and $CandidateCommit -ne $candidate.candidate_commit) { throw 'Candidate commit does not match manifest.' }
$CandidateCommit = $candidate.candidate_commit
$candidateVersion = $candidate.version

$timestamp = Get-Date -Format 'yyyyMMdd-HHmmss'
$bundle = Join-Path $OutputRoot "v$($candidateVersion)-$timestamp-$SmokeMode-$([Guid]::NewGuid().ToString('N'))"
$logPath = Join-Path $bundle 'progress.log'
$resultPath = Join-Path $bundle 'result.json'
$statusPath = Join-Path $bundle 'status.json'
$statusEventLogPath = Join-Path $bundle 'status-window.log'
New-Item -ItemType Directory -Force -Path $bundle | Out-Null

$trackedProcesses = @()
$statusWindowProcess = $null

function Write-ProgressLine([string]$Message) {
    $line = "$(Get-Date -Format o) $Message"
    Add-Content -Path $logPath -Value $line -Encoding utf8
    Write-Host $line
}
function Save-Results {
    $temporaryResultPath = "$resultPath.tmp"
    $results | ConvertTo-Json -Depth 10 | Set-Content $temporaryResultPath -Encoding utf8
    Move-Item -Path $temporaryResultPath -Destination $resultPath -Force
}
function Show-LocalStatus([string]$Message, [string]$Title) {
    try {
        if ($SimulateNotificationFailure) { throw 'Simulated notification failure.' }
        Add-Type -AssemblyName System.Windows.Forms
        [void][Windows.Forms.MessageBox]::Show($Message, $Title, [Windows.Forms.MessageBoxButtons]::OK, [Windows.Forms.MessageBoxIcon]::Information)
    } catch {
        Write-ProgressLine "LOCAL_NOTIFICATION_FAILED: $($_.Exception.Message)"
    }
}
function Save-AcceptanceStatus([string]$Headline, [string]$Detail, [bool]$Terminal = $false) {
    $temporaryStatusPath = "$statusPath.tmp"
    [ordered]@{
        headline = $Headline
        detail = $Detail
        terminal = $Terminal
        updatedAt = (Get-Date).ToString('o')
    } | ConvertTo-Json | Set-Content $temporaryStatusPath -Encoding utf8
    Move-Item -Path $temporaryStatusPath -Destination $statusPath -Force
}
function Start-AcceptanceStatusWindow {
    try {
        if ($SimulateNotificationFailure) { throw 'Simulated notification failure.' }
        if (-not [Environment]::UserInteractive) {
            Write-ProgressLine 'LOCAL_STATUS_WINDOW_SKIPPED: non-interactive session; use status.json.'
            return
        }
        $statusScript = Join-Path $PSScriptRoot 'show_offline_acceptance_status.ps1'
        if (-not (Test-Path $statusScript -PathType Leaf)) { throw "Status window script missing: $statusScript" }
        $script:statusWindowProcess = Start-Process -FilePath powershell.exe -ArgumentList '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $statusScript, '-StatusPath', $statusPath, '-EventLogPath', $statusEventLogPath -PassThru
        $results.statusWindow = [ordered]@{ processId = $statusWindowProcess.Id; statusPath = $statusPath; eventLogPath = $statusEventLogPath }
        Write-ProgressLine "LOCAL_STATUS_WINDOW_STARTED: pid=$($statusWindowProcess.Id)"
    } catch {
        $results.statusWindowError = $_.Exception.Message
        Write-ProgressLine "LOCAL_NOTIFICATION_FAILED: $($_.Exception.Message)"
    }
}
function Register-HarnessProcess([Diagnostics.Process]$Process) {
    # Windows PowerShell 5.1 loses ExitCode after exit unless the handle is retained.
    $null = $Process.Handle
    $script:trackedProcesses += $Process
    return $Process
}
function Get-ProcessTreeIds([int]$RootProcessId) {
    $processIds = New-Object 'System.Collections.Generic.List[int]'
    $pending = New-Object 'System.Collections.Generic.Queue[int]'
    $pending.Enqueue($RootProcessId)
    while ($pending.Count -gt 0) {
        $parentProcessId = $pending.Dequeue()
        foreach ($child in @(Get-CimInstance Win32_Process -Filter "ParentProcessId = $parentProcessId" -ErrorAction SilentlyContinue)) {
            $childProcessId = [int]$child.ProcessId
            $processIds.Add($childProcessId)
            $pending.Enqueue($childProcessId)
        }
    }
    return $processIds.ToArray()
}
function Stop-HarnessProcessTree([Diagnostics.Process]$Process) {
    if ($Process.HasExited) { return }
    $processIds = @(Get-ProcessTreeIds $Process.Id) + $Process.Id
    foreach ($processId in ($processIds | Sort-Object -Descending -Unique)) {
        Stop-Process -Id $processId -Force -ErrorAction SilentlyContinue
    }
}
function Invoke-Captured([string]$Name, [string]$FilePath, [string[]]$Arguments, [int]$TimeoutSeconds) {
    $stdout = Join-Path $bundle "$Name.stdout.log"
    $stderr = Join-Path $bundle "$Name.stderr.log"
    $process = Register-HarnessProcess (Start-Process -FilePath $FilePath -ArgumentList $Arguments -PassThru -RedirectStandardOutput $stdout -RedirectStandardError $stderr)
    $timedOut = -not $process.WaitForExit($TimeoutSeconds * 1000)
    if ($timedOut) {
        Stop-HarnessProcessTree $process
        $exitCode = $null
    } else {
        $process.WaitForExit()
        $exitCode = $process.ExitCode
    }
    [pscustomobject]@{ name = $Name; exitCode = $exitCode; timedOut = $timedOut; stdout = $stdout; stderr = $stderr }
}
function Get-DataPlaneState {
    $proxy = Get-ItemProperty 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
    $processes = @(Get-Process xray, 'sing-box' -ErrorAction SilentlyContinue | Select-Object ProcessName,Id)
    $tunnel = @(Get-NetAdapter -ErrorAction SilentlyContinue | Where-Object { $_.Name -like 'happ-*' } | Select-Object Name,Status,ifIndex)
    $tunnelIndices = @($tunnel | Select-Object -ExpandProperty ifIndex)
    $tunnelDefaultRoutes = @(Get-NetRoute -AddressFamily IPv4 -ErrorAction SilentlyContinue | Where-Object { $_.DestinationPrefix -eq '0.0.0.0/0' -and $_.ifIndex -in $tunnelIndices } | Select-Object DestinationPrefix,InterfaceAlias,NextHop,RouteMetric,ifIndex)
    $envProxy = @(Get-ChildItem Env: | Where-Object { $_.Name -in 'HTTP_PROXY','HTTPS_PROXY','ALL_PROXY' -and $_.Value } | Select-Object -ExpandProperty Name)
    $hasPac = $null -ne $proxy.PSObject.Properties['AutoConfigURL'] -and [bool]$proxy.AutoConfigURL
    $enabled = $null -ne $proxy.PSObject.Properties['ProxyEnable'] -and [bool]$proxy.ProxyEnable
    [pscustomobject]@{ xrayOrSingBox = $processes; proxyEnabled = $enabled; proxyVariables = $envProxy; pac = $hasPac; happTunnel = $tunnel; happTunnelDefaultRoutes = $tunnelDefaultRoutes; clean = ($processes.Count -eq 0 -and -not $enabled -and -not $hasPac -and -not $envProxy.Count -and $tunnelDefaultRoutes.Count -eq 0) }
}
function Invoke-BoundedDiagnostic([string]$Name, [string]$Command, [int]$TimeoutSeconds = 15) {
    $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes("`$ErrorActionPreference = 'Stop'; & { $Command } | ConvertTo-Json -Depth 6 -Compress"))
    $captured = Invoke-Captured "diagnostic-$Name" 'powershell.exe' @('-NoProfile','-NonInteractive','-EncodedCommand',$encoded) $TimeoutSeconds
    $status = if ($captured.timedOut) { 'TIMEOUT' } elseif ($captured.exitCode -eq 0) { 'PASS' } else { 'PARTIAL' }
    # In Windows PowerShell 5.1 Get-Content wraps text with PSDrive and
    # PSProvider. Serializing that graph at report depth can exhaust memory.
    [pscustomobject]@{ name=$Name; status=$status; command=$captured; payload=if($status -eq 'PASS'){[IO.File]::ReadAllText($captured.stdout)}else{$null} }
}
function Get-NetworkSnapshot {
    $diagnostics = @(
        Invoke-BoundedDiagnostic 'adapters' 'Get-NetAdapter | Select-Object Name,InterfaceDescription,Status,ifIndex,HardwareInterface,Virtual'
        Invoke-BoundedDiagnostic 'ipConfiguration' 'Get-NetIPConfiguration | Select-Object InterfaceAlias,InterfaceIndex,@{Name="IPv4Address";Expression={$_.IPv4Address.IPAddress}},@{Name="IPv4DefaultGateway";Expression={$_.IPv4DefaultGateway.NextHop}},@{Name="DnsServer";Expression={$_.DnsServer.ServerAddresses}}'
        Invoke-BoundedDiagnostic 'defaultRoutes' 'Get-NetRoute -AddressFamily IPv4 | Where-Object DestinationPrefix -eq "0.0.0.0/0" | Select-Object InterfaceAlias,InterfaceIndex,NextHop,RouteMetric,ifMetric'
        Invoke-BoundedDiagnostic 'dns' 'Get-DnsClientServerAddress | Select-Object InterfaceAlias,InterfaceIndex,AddressFamily,ServerAddresses'
    )
    [pscustomobject]@{
        timestamp = (Get-Date).ToString('o')
        status = if (@($diagnostics | Where-Object status -eq 'TIMEOUT').Count -gt 0) { 'TIMEOUT' } elseif (@($diagnostics | Where-Object status -ne 'PASS').Count -gt 0) { 'PARTIAL' } else { 'PASS' }
        diagnostics = $diagnostics
        processes = @(Get-Process Happ,xray,'sing-box',winws2,Unbound -ErrorAction SilentlyContinue | Select-Object ProcessName,Id)
    }
}
function Invoke-WebProbes {
    $targets = @(
        @{ name='Cloudflare'; url='https://www.cloudflare.com/' },
        @{ name='YouTube'; url='https://www.youtube.com/' },
        @{ name='Discord'; url='https://discord.com/' },
        @{ name='Steam'; url='https://store.steampowered.com/' }
    )
    foreach ($target in $targets) {
        $watch = [Diagnostics.Stopwatch]::StartNew()
        try {
            $request = [Net.HttpWebRequest]::Create($target.url); $request.Timeout = 10000; $request.ReadWriteTimeout = 10000; $request.AllowAutoRedirect = $true; $request.UserAgent = "UnboundAcceptance/$candidateVersion"
            $response = $request.GetResponse(); $code = [int]$response.StatusCode; $response.Close()
            [pscustomobject]@{ name=$target.name; url=$target.url; ok=($code -ge 200 -and $code -lt 400); httpStatus=$code; elapsedMs=$watch.ElapsedMilliseconds; error=$null }
        } catch { [pscustomobject]@{ name=$target.name; url=$target.url; ok=$false; httpStatus=$null; elapsedMs=$watch.ElapsedMilliseconds; error=$_.Exception.Message } }
    }
}

function Get-AcceptanceVerdict([object[]]$Stages) {
    $requiredStages = @('CLEAN_WINDOW','KERNEL','RECOMMENDED_FIELD','TLS_PROBE_OUTPUT','CONCURRENT_START','AUTOTUNE','LAUNCHERS','CLEANUP')
    foreach ($stageName in $requiredStages) {
        $stageRecords = @($Stages | Where-Object { $_.name -eq $stageName })
        if ($stageRecords.Count -ne 1 -or $stageRecords[0].status -ne 'PASS') {
            return 'FAIL'
        }
    }
    return 'PASS'
}
function Get-CapturedStageResult([string]$Name, [object]$Captured) {
    if ($Captured.timedOut) {
        return [pscustomobject]@{ name=$Name; status='FAIL'; error='PROCESS_TIMEOUT'; at=(Get-Date).ToString('o') }
    }
    if ($Captured.exitCode -ne 0) {
        return [pscustomobject]@{ name=$Name; status='FAIL'; error="PROCESS_EXIT_$($Captured.exitCode)"; at=(Get-Date).ToString('o') }
    }
    return [pscustomobject]@{ name=$Name; status='PASS'; error=$null; at=(Get-Date).ToString('o') }
}

function Get-RecommendedStageResult([object]$Run) {
    if ($Run.timedOut) {
        return [pscustomobject]@{ name='RECOMMENDED_FIELD'; status='FAIL'; error='PROCESS_TIMEOUT'; at=(Get-Date).ToString('o') }
    }
    if ($Run.exitCode -ne 0) {
        return [pscustomobject]@{ name='RECOMMENDED_FIELD'; status='FAIL'; error="PROCESS_EXIT_$($Run.exitCode)"; at=(Get-Date).ToString('o') }
    }
    if (@($Run.probes).Count -ne 4 -or @($Run.probes | Where-Object { -not $_.ok }).Count -ne 0) {
        return [pscustomobject]@{ name='RECOMMENDED_FIELD'; status='FAIL'; error='WEB_PROBE_FAILED'; at=(Get-Date).ToString('o') }
    }
    if (-not $Run.ownedAcrossProbes -or @($Run.activeState.processes | Where-Object { $_.ProcessName -eq 'winws2' }).Count -ne 1) {
        return [pscustomobject]@{ name='RECOMMENDED_FIELD'; status='FAIL'; error='WINWS2_OWNERSHIP_INVALID'; at=(Get-Date).ToString('o') }
    }
    return [pscustomobject]@{ name='RECOMMENDED_FIELD'; status='PASS'; error=$null; at=(Get-Date).ToString('o') }
}

function Invoke-HarmlessSmoke {
    $resolvedCandidateDirectory = (Resolve-Path $CandidateDirectory -ErrorAction Stop).Path
    $results.worker = [ordered]@{
        processId = $PID
        workingDirectory = (Get-Location).Path
        expectedWorkingDirectory = $resolvedCandidateDirectory
        resultEncoding = 'UTF-8'
        progressEncoding = 'UTF-8'
    }
    if ($results.worker.workingDirectory -ne $resolvedCandidateDirectory) {
        throw "Worker current directory mismatch: expected $resolvedCandidateDirectory, got $($results.worker.workingDirectory)"
    }

    $results.stages += [pscustomobject]@{ name = 'WORKER_READY'; status = 'PASS'; at = (Get-Date).ToString('o') }
    Write-ProgressLine "WORKER_READY mode=$SmokeMode"
    Save-Results

    switch ($SmokeMode) {
        'DetachedWorker' {
            Start-Sleep -Seconds $SmokeSleepSeconds
            $results.stages += [pscustomobject]@{ name = 'DETACHED_WORKER_RUNTIME'; status = 'PASS'; at = (Get-Date).ToString('o') }
            Write-ProgressLine 'DETACHED_WORKER_RUNTIME=PASS'
        }
        'ForcedFailure' {
            $child = Register-HarnessProcess (Start-Process -FilePath powershell.exe -ArgumentList '-NoProfile', '-Command', 'Start-Sleep -Seconds 30' -PassThru)
            $results.ownedChildProcessId = $child.Id
            $results.stages += [pscustomobject]@{ name = 'FORCED_SMOKE'; status = 'RUNNING'; at = (Get-Date).ToString('o') }
            Save-Results
            throw 'FORCED_SMOKE_FAILURE: intentional worker exception'
        }
        'DnsBaseline' {
            $dnsTargets = @('www.youtube.com','discord.com','store.steampowered.com','www.cloudflare.com')
            $results.dnsBaseline = @(
                foreach ($target in $dnsTargets) {
                    $watch = [Diagnostics.Stopwatch]::StartNew()
                    try {
                        $records = @(Resolve-DnsName -Name $target -ErrorAction Stop | Where-Object { $_.Type -in 'A','AAAA' } | Select-Object Name,Type,IPAddress,Server)
                        [pscustomobject]@{ name=$target; records=$records; latencyMs=$watch.ElapsedMilliseconds; error=$null; category='PASS' }
                    } catch {
                        [pscustomobject]@{ name=$target; records=@(); latencyMs=$watch.ElapsedMilliseconds; error=$_.Exception.Message; category='DNS_ERROR' }
                    }
                }
            )
            $results.stages += [pscustomobject]@{ name = 'DNS_HARNESS_RUNTIME'; status = 'PASS'; at = (Get-Date).ToString('o') }
            Write-ProgressLine 'DNS_HARNESS_RUNTIME=PASS'
        }
        'StatusWindow' {
            Save-AcceptanceStatus 'CLEAN WINDOW DETECTED' 'STATUS SMOKE: ACCEPTANCE RUNNING — DO NOT ENABLE HAPP'
            Start-Sleep -Seconds $SmokeSleepSeconds
            Save-AcceptanceStatus 'ACCEPTANCE PASSED' "CLEANUP COMPLETE`nSAFE TO RE-ENABLE HAPP" $true
            $results.stages += [pscustomobject]@{ name = 'STATUS_WINDOW_RUNTIME'; status = 'PASS'; at = (Get-Date).ToString('o') }
            Write-ProgressLine 'STATUS_WINDOW_RUNTIME=PASS'
        }
    }
}

function Invoke-RecommendedMatrix([string]$FilePath) {
    $stdout = Join-Path $bundle 'recommended.stdout.log'
    $stderr = Join-Path $bundle 'recommended.stderr.log'
    Write-ProgressLine "  - Starting Recommended profile (run duration: ${ProfileSeconds}s)..."
    $process = Register-HarnessProcess (Start-Process -FilePath $FilePath -ArgumentList '--cli','--profile','rec',"--run-duration=$($ProfileSeconds)s" -PassThru -RedirectStandardOutput $stdout -RedirectStandardError $stderr)
    Start-Sleep -Seconds ([Math]::Min(10, $ProfileSeconds))
    Write-ProgressLine "  - Running web probes (Cloudflare, YouTube, Discord, Steam)..."
    $activeState = Get-NetworkSnapshot
    $owners = @($activeState.processes | Where-Object { $_.ProcessName -eq 'winws2' })
    $owned = -not $process.HasExited -and $owners.Count -eq 1 -and $owners[0].Id -in @(Get-ProcessTreeIds $process.Id)
    $probes = @()
    if ($owned) {
        $probes = @(Invoke-WebProbes)
        $owned = -not $process.HasExited -and $owners[0].Id -in @(Get-ProcessTreeIds $process.Id)
    }
    foreach ($pr in $probes) {
        $pStatus = if ($pr.ok) { "OK ($($pr.httpStatus), $($pr.elapsedMs)ms)" } else { "FAIL ($($pr.error))" }
        Write-ProgressLine "    * $($pr.name): $pStatus"
    }
    Write-ProgressLine "  - Waiting for profile to finish run duration..."
    $timedOut = -not $process.WaitForExit(($ProfileSeconds + 35) * 1000)
    if ($timedOut) {
        Stop-HarnessProcessTree $process
        $exitCode = $null
    } else {
        $process.WaitForExit()
        $exitCode = $process.ExitCode
    }
    [pscustomobject]@{ exitCode=$exitCode; timedOut=$timedOut; activeState=$activeState; ownedAcrossProbes=$owned; probes=$probes; stdout=$stdout; stderr=$stderr }
}
function Invoke-ProfileOwnershipSmoke([string]$FilePath, [int]$DurationSeconds) {
    $catalog = Invoke-Captured 'profile-catalog' $FilePath @('--list-profiles','--json') 30
    if ($catalog.timedOut -or $catalog.exitCode -ne 0) {
        return [pscustomobject]@{ status='FAIL'; error='PROFILE_CATALOG_UNAVAILABLE'; records=@(); maxConcurrentWinws2=$null; startConflicts=$null; runningEmptyProfile=$null; finalWinws2=$null }
    }
    try { $profileSets = Get-Content $catalog.stdout -Raw | ConvertFrom-Json -ErrorAction Stop } catch {
        return [pscustomobject]@{ status='FAIL'; error='PROFILE_CATALOG_MALFORMED'; records=@(); maxConcurrentWinws2=$null; startConflicts=$null; runningEmptyProfile=$null; finalWinws2=$null }
    }
    if (@(Get-Process winws2 -ErrorAction SilentlyContinue).Count -ne 0) {
        return [pscustomobject]@{ status='FAIL'; error='PREEXISTING_WINWS2'; records=@(); maxConcurrentWinws2=$null; startConflicts=$null; runningEmptyProfile=$null; finalWinws2=@(Get-Process winws2 -ErrorAction SilentlyContinue).Count }
    }

    $records = @()
    $maxConcurrentWinws2 = 0
    $startConflicts = 0
    $runningEmptyProfile = 0
    $totalProfiles = @(foreach ($eng in $profileSets.PSObject.Properties) { foreach ($p in @($eng.Value)) { if ($p -ne 'Custom Profile') { $p } } }).Count
    $profileIndex = 0
    foreach ($engine in $profileSets.PSObject.Properties) {
        foreach ($profile in @($engine.Value)) {
            if ($profile -eq 'Custom Profile') {
                Write-ProgressLine 'Skipping Custom Profile: user Lua is outside elevated acceptance.'
                continue
            }
            $profileIndex++
            Write-ProgressLine "  [$profileIndex/$totalProfiles] Testing profile: $profile"
            $stdout = Join-Path $bundle "ownership-$([Guid]::NewGuid().ToString('N')).stdout.log"
            $stderr = Join-Path $bundle "ownership-$([Guid]::NewGuid().ToString('N')).stderr.log"
            $process = Register-HarnessProcess (Start-Process -FilePath $FilePath -ArgumentList '--cli',"`"--profile=$profile`"","--run-duration=$($DurationSeconds)s" -PassThru -RedirectStandardOutput $stdout -RedirectStandardError $stderr)
            $readyDeadline = (Get-Date).AddSeconds(10)
            do {
                $ownedPids = @(Get-ProcessTreeIds $process.Id | ForEach-Object { Get-Process -Id $_ -ErrorAction SilentlyContinue } | Where-Object { $_.ProcessName -eq 'winws2' } | Select-Object -ExpandProperty Id)
                $activeWinws2 = @(Get-Process winws2 -ErrorAction SilentlyContinue)
                if ($ownedPids.Count -eq 1 -and $activeWinws2.Count -eq 1) { break }
                Start-Sleep -Milliseconds 200
            } while ((Get-Date) -lt $readyDeadline)
            $maxConcurrentWinws2 = [Math]::Max($maxConcurrentWinws2, $activeWinws2.Count)
            if ($ownedPids.Count -ne 1) { $startConflicts++ }
            $winwsPid = if ($ownedPids.Count -eq 1) { $ownedPids[0] } else { $null }
            $aliveAfterStart = if ($winwsPid) { $null -ne (Get-Process -Id $winwsPid -ErrorAction SilentlyContinue) } else { $false }
            if (-not $aliveAfterStart) { $startConflicts++ }
            $timedOut = -not $process.WaitForExit(($DurationSeconds + 35) * 1000)
            if ($timedOut) {
                Stop-HarnessProcessTree $process
                $startConflicts++
            } else {
                $process.WaitForExit()
                if ($process.ExitCode -ne 0) { $startConflicts++ }
            }
            $aliveAfterStop = if ($winwsPid) { $null -ne (Get-Process -Id $winwsPid -ErrorAction SilentlyContinue) } else { $true }
            if ($aliveAfterStop) { $startConflicts++ }
            $emptyProfile = (Select-String -Path $stdout -Pattern 'Profile:\s*$' -Quiet)
            if ($emptyProfile) { $runningEmptyProfile++ }
            $records += [pscustomobject]@{ engine=$engine.Name; profile=$profile; processId=$process.Id; winws2Pid=$winwsPid; aliveAfterStart=$aliveAfterStart; aliveAfterStop=$aliveAfterStop; launcherExitCode=if($process.HasExited){$process.ExitCode}else{$null}; stdout=$stdout; stderr=$stderr }
        }
    }
    $finalWinws2 = @(Get-Process winws2 -ErrorAction SilentlyContinue).Count
    $status = if ($records.Count -gt 0 -and $maxConcurrentWinws2 -eq 1 -and $startConflicts -eq 0 -and $runningEmptyProfile -eq 0 -and $finalWinws2 -eq 0) { 'PASS' } else { 'FAIL' }
    $error = if ($status -eq 'PASS') { $null } else { 'OWNERSHIP_LIFECYCLE_FAILED' }
    return [pscustomobject]@{ status=$status; error=$error; records=$records; maxConcurrentWinws2=$maxConcurrentWinws2; startConflicts=$startConflicts; runningEmptyProfile=$runningEmptyProfile; finalWinws2=$finalWinws2 }
}

$previousAppData = $env:APPDATA
$runtimeBefore = $null
$results = [ordered]@{ version=$candidateVersion; mode=$SmokeMode; startedAt=(Get-Date).ToString('o'); candidateDirectory=$CandidateDirectory; candidateCommit=$CandidateCommit; archivePath=$ArchivePath; stages=@(); execution_state='RUNNING'; acceptance_verdict='INVALID' }
try {
    if ($SmokeMode -in 'Acceptance', 'StatusWindow') {
        Start-AcceptanceStatusWindow
        Save-AcceptanceStatus 'ACCEPTANCE WORKER STARTED' 'Waiting for the local clean data plane.'
    }
    if ($SmokeMode -ne 'Acceptance') {
        Invoke-HarmlessSmoke
        $results.execution_state = 'COMPLETE'
        return
    }
    $admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
function Invoke-LauncherSmoke([string]$LauncherPath) {
    $name = Split-Path $LauncherPath -Leaf
    Write-ProgressLine "  [Launcher] Testing: $name"
    $stdout = Join-Path $bundle "$name.stdout.log"
    $stderr = Join-Path $bundle "$name.stderr.log"
    $command = "`"$LauncherPath`""
    $process = Register-HarnessProcess (Start-Process -FilePath $env:ComSpec -ArgumentList '/d','/c',$command -PassThru -RedirectStandardOutput $stdout -RedirectStandardError $stderr)
    Start-Sleep -Seconds 8
    $engineStarted = @(Get-ProcessTreeIds $process.Id | ForEach-Object { Get-Process -Id $_ -ErrorAction SilentlyContinue } | Where-Object { $_.ProcessName -in 'Unbound','winws2' } | Select-Object ProcessName,Id)
    $started = $engineStarted.Count -gt 0
    if (-not $started -and (Split-Path $LauncherPath -Leaf) -eq 'general_autotune.cmd' -and $process.HasExited) {
        $started = -not (Test-AutoTuneTerminalResult ([pscustomobject]@{ timedOut=$false; exitCode=$process.ExitCode; stdout=$stdout }))
    }
    Stop-HarnessProcessTree $process
    $process.WaitForExit(10000) | Out-Null
    [pscustomobject]@{ name=(Split-Path $LauncherPath -Leaf); started=$started; launcherExitCode=if ($process.HasExited) {$process.ExitCode} else {$null}; stdout=$stdout; stderr=$stderr }
}

    if (-not $admin) { throw 'Run this harness elevated. It never changes Happ, routes, DNS, or proxy settings.' }
    $exe = Join-Path $CandidateDirectory 'Unbound.exe'
    $env:APPDATA = Join-Path $bundle 'appdata'
    Assert-WindowsExecutable $CandidateDirectory $candidate
    $results.bundleHashVerification = 'PASS'
    $results.executableSha256 = $candidate.exe_sha256
    $results.executableVersion = $candidate.version
    $results.archiveSha256 = if ($ArchivePath -and (Test-Path $ArchivePath -PathType Leaf)) { (Get-FileHash $ArchivePath -Algorithm SHA256).Hash } else { $null }
    $results.preCleanSnapshot = Get-NetworkSnapshot
    $results.stages += [pscustomobject]@{ name='PREPARED'; status='PASS'; at=(Get-Date).ToString('o') }
    Write-ProgressLine 'PREPARED. The local worker is waiting for a clean data plane; no OMP connection is required.'
    Save-Results
    $deadline = (Get-Date).AddSeconds($CleanWaitSeconds)
    do { $clean = Get-DataPlaneState; if ($clean.clean) { break }; Start-Sleep -Seconds 2 } while ((Get-Date) -lt $deadline)
    $results.cleanDataPlane = $clean
    if (-not $clean.clean) {
        $results.stages += [pscustomobject]@{ name='CLEAN_WINDOW'; status='FAIL'; error='DATA_PLANE_NOT_CLEAN'; at=(Get-Date).ToString('o') }
        throw "Timed out waiting for a clean data plane after $CleanWaitSeconds seconds."
    }
    $results.cleanNetworkSnapshot = Get-NetworkSnapshot
    $runtimeBefore = Get-WindowsRuntimeSnapshot
    $results.stages += [pscustomobject]@{ name='CLEAN_WINDOW'; status='PASS'; at=(Get-Date).ToString('o') }
    Save-AcceptanceStatus 'CLEAN WINDOW DETECTED' 'ACCEPTANCE RUNNING — DO NOT ENABLE HAPP'
    Save-Results
    $dnsTargets = @('www.youtube.com','discord.com','store.steampowered.com','www.cloudflare.com')
    $results.dnsBaseline = @(
        foreach ($target in $dnsTargets) {
            $watch = [Diagnostics.Stopwatch]::StartNew()
            try {
                $records = @(Resolve-DnsName -Name $target -ErrorAction Stop | Where-Object { $_.Type -in 'A','AAAA' } | Select-Object Name,Type,IPAddress,Server)
                [pscustomobject]@{ name=$target; records=$records; latencyMs=$watch.ElapsedMilliseconds; error=$null; category='PASS' }
            } catch {
                [pscustomobject]@{ name=$target; records=@(); latencyMs=$watch.ElapsedMilliseconds; error=$_.Exception.Message; category='DNS_ERROR' }
            }
        }
    )
    Write-ProgressLine '[1/6] Running Kernel acceptance...'
    $results.cleanWebBaseline = @(Invoke-WebProbes)
    $results.kernelAcceptance = Invoke-Captured 'kernel-acceptance' $exe @('--acceptance-test') 90
    $results.stages += Get-CapturedStageResult 'KERNEL' $results.kernelAcceptance
    if ($results.stages[-1].status -ne 'PASS') { throw "Kernel acceptance failed closed: $($results.stages[-1].error)" }
    Write-ProgressLine 'KERNEL PASSED'
    Write-ProgressLine '[2/6] Running built-in profile lifecycle checks...'
    $results.ownershipSmoke = Invoke-ProfileOwnershipSmoke $exe ([Math]::Min($ProfileSeconds, 10))
    $results.stages += [pscustomobject]@{ name='CONCURRENT_START'; status=$results.ownershipSmoke.status; error=$results.ownershipSmoke.error; at=(Get-Date).ToString('o') }
    if ($results.stages[-1].status -ne 'PASS') { throw "Profile ownership acceptance failed closed: $($results.stages[-1].error)" }
    Write-ProgressLine 'CONCURRENT_START PASSED'
    Write-ProgressLine '[3/6] Running Recommended profile field probe...'
    $results.recommendedField = Invoke-RecommendedMatrix $exe
    $results.stages += Get-RecommendedStageResult $results.recommendedField
    if ($results.stages[-1].status -ne 'PASS') { throw "Recommended field acceptance failed closed: $($results.stages[-1].error)" }
    Write-ProgressLine 'RECOMMENDED_FIELD PASSED'
    Write-ProgressLine '[4/6] Collecting CLI TLS probes...'
    $probe = Invoke-Captured 'tls' $exe @('--test') 90
    $results.tlsProbe = $probe
    $stage = Get-TlsProbeStage $probe.exitCode $probe.timedOut $probe.stdout
    $results.stages += $stage
    if ($stage.status -ne 'PASS') { throw "TLS report failed: $($stage.error)" }
    Write-ProgressLine "TLS report complete. Reachable: $($stage.reachable.Count); failed: $($stage.failed.Count)."
    Write-ProgressLine '[5/6] Running AutoTune benchmark...'
    $results.autoTune = Invoke-Captured 'autotune' $exe @('--cli','--autotune',"--run-duration=$($ProfileSeconds)s") $AutoTuneSeconds
    $autoError = Test-AutoTuneTerminalResult $results.autoTune
    $results.stages += [pscustomobject]@{ name='AUTOTUNE'; status=if ($autoError) {'FAIL'} else {'PASS'}; error=$autoError; at=(Get-Date).ToString('o') }
    if ($autoError) { throw "AutoTune acceptance failed closed: $autoError" }
    Write-ProgressLine 'AUTOTUNE PASSED'
    Save-Results
    Write-ProgressLine '[6/6] Running Launchers smoke...'
    $results.launcherSmoke = @(
        foreach ($launcher in 'general_recommended.cmd','general_autotune.cmd','general_universal.cmd','general_alt1_multisplit.cmd','general_alt2_fake_tls.cmd','service_control.cmd') {
            $path = Join-Path $CandidateDirectory $launcher
            if (-not (Test-Path $path -PathType Leaf)) { [pscustomobject]@{ name=$launcher; started=$false; failure='MISSING' } } else { Invoke-LauncherSmoke $path }
        }
    )
    if (@($results.launcherSmoke | Where-Object { -not $_.started }).Count -ne 0) {
        $results.stages += [pscustomobject]@{ name='LAUNCHERS'; status='FAIL'; error='LAUNCHER_START_FAILED'; at=(Get-Date).ToString('o') }
        throw 'Launcher acceptance failed closed.'
    }
    $results.stages += [pscustomobject]@{ name='LAUNCHERS'; status='PASS'; error=$null; at=(Get-Date).ToString('o') }
    Write-ProgressLine 'LAUNCHERS PASSED'
    Save-Results
    $results.execution_state = 'COMPLETE'
    $results.acceptance_verdict = 'INVALID'
} catch {
    $results.execution_state = 'FAILED'
    $results.acceptance_verdict = 'FAIL'
    $results.failure = [ordered]@{ stage = if ($SmokeMode -eq 'ForcedFailure') { 'FORCED_SMOKE' } else { 'HARNESS' }; error = $_.Exception.Message }
    Write-ProgressLine "FAILED: $($_.Exception.Message)"
} finally {
    $env:APPDATA = $previousAppData
    foreach ($process in $trackedProcesses) {
        Stop-HarnessProcessTree $process
        $process.WaitForExit(10000) | Out-Null
    }
    $results.ownedChildrenAliveAfterCleanup = @(
        $trackedProcesses | Where-Object { -not $_.HasExited }
    ).Count
    if ($statusWindowProcess -and $statusWindowProcess.HasExited) {
        $results.statusWindowExitedBeforeTerminal = $true
        Write-ProgressLine 'LOCAL_NOTIFICATION_FAILED: Status window exited before terminal acceptance status.'
    }
    $results.cleanupSnapshot = Get-NetworkSnapshot
    $cleanupWinws = @($results.cleanupSnapshot.processes | Where-Object { $_.ProcessName -eq 'winws2' }).Count
    $remaining = $results.ownedChildrenAliveAfterCleanup + $cleanupWinws
    if ($SmokeMode -eq 'Acceptance') {
        $cleanup = Get-WindowsCleanupStage $runtimeBefore $remaining
    } else {
        $cleanup = [pscustomobject]@{ name='CLEANUP'; status=if ($remaining) {'FAIL'} else {'PASS'}; at=(Get-Date).ToString('o') }
    }
    $cleanupStatus = $cleanup.status
    $results.stages += $cleanup
    if ($results.execution_state -eq 'COMPLETE') {
        $results.acceptance_verdict = Get-AcceptanceVerdict $results.stages
    }
    $failedStage = $results.stages | Where-Object { $_.status -ne 'PASS' } | Select-Object -First 1 -ExpandProperty name
    if (-not $failedStage) { $failedStage = 'HARNESS' }
    $finalHeadline = if ($results.acceptance_verdict -eq 'PASS') { 'ACCEPTANCE PASSED' } else { 'ACCEPTANCE FAILED' }
    $finalDetail = if ($cleanupStatus -eq 'PASS') { "CLEANUP COMPLETE`nSAFE TO RE-ENABLE HAPP" } else { 'CLEANUP NOT CONFIRMED: check processes, WinDivert and runtime files.' }
    if ($results.acceptance_verdict -ne 'PASS') { $finalDetail = "Failed stage: $failedStage`n$finalDetail" }
    Save-AcceptanceStatus $finalHeadline $finalDetail $true
    $results.finishedAt = (Get-Date).ToString('o')
    Save-Results
    Write-ProgressLine "ACCEPTANCE $($results.acceptance_verdict). Local bundle: $bundle"
    Write-Host "ACCEPTANCE $($results.acceptance_verdict)" -ForegroundColor $(if ($results.acceptance_verdict -eq 'PASS') {'Green'} else {'Red'})
    Write-Host 'Acceptance evidence is available in the local bundle.' -ForegroundColor Green
    if ($SimulateNotificationFailure) {
        Show-LocalStatus "ACCEPTANCE $($results.acceptance_verdict)`nEvidence is available in the local bundle." "UNBOUND v$candidateVersion acceptance"
    }
}
if ($results.acceptance_verdict -ne 'PASS') { exit 1 }
