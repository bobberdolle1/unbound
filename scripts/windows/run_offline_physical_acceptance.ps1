#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)] [string]$CandidateDirectory,
    [string]$OutputRoot = (Join-Path $env:USERPROFILE 'Documents\UnboundAcceptance'),
    [int]$CleanWaitSeconds = 600,
    [ValidateRange(1, 1800)] [int]$ProfileSeconds = 45,
    [ValidateRange(1, 3600)] [int]$AutoTuneSeconds = 420,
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
        foreach ($child in @(Get-CimInstance Win32_Process -Filter "ParentProcessId = $parentProcessId" -OperationTimeoutSec 3 -ErrorAction SilentlyContinue)) {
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
function Start-HarnessCapture([string]$Name, [string]$FilePath, [string[]]$Arguments, [string]$InputPath) {
    $stdout = Join-Path $bundle "$Name.stdout.log"
    $stderr = Join-Path $bundle "$Name.stderr.log"
    $options = @{}
    if ($InputPath) { $options.RedirectStandardInput = $InputPath }
    $process = Register-HarnessProcess (Start-Process -FilePath $FilePath -ArgumentList $Arguments -PassThru -RedirectStandardOutput $stdout -RedirectStandardError $stderr @options)
    [pscustomobject]@{ name=$Name; process=$process; stdout=$stdout; stderr=$stderr }
}
function Complete-HarnessCapture($Capture, [int]$TimeoutMs) {
    $process = $Capture.process
    $timedOut = -not $process.WaitForExit($TimeoutMs)
    if ($timedOut) {
        Stop-HarnessProcessTree $process
        $exitCode = $null
    } else {
        $process.WaitForExit()
        $exitCode = $process.ExitCode
    }
    [pscustomobject]@{ name=$Capture.name; exitCode=$exitCode; timedOut=$timedOut; stdout=$Capture.stdout; stderr=$Capture.stderr }
}
function Invoke-Captured([string]$Name, [string]$FilePath, [string[]]$Arguments, [int]$TimeoutSeconds, [string]$InputPath) {
    $capture = Start-HarnessCapture $Name $FilePath $Arguments $InputPath
    Complete-HarnessCapture $capture ($TimeoutSeconds * 1000)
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
function Get-NetworkSnapshot([string]$Phase) {
    $diagnostics = @(
        Invoke-BoundedDiagnostic "$Phase-adapters" 'Get-NetAdapter | Select-Object Name,InterfaceDescription,Status,ifIndex,HardwareInterface,Virtual'
        Invoke-BoundedDiagnostic "$Phase-ipConfiguration" 'Get-NetIPConfiguration | Select-Object InterfaceAlias,InterfaceIndex,@{Name="IPv4Address";Expression={$_.IPv4Address.IPAddress}},@{Name="IPv4DefaultGateway";Expression={$_.IPv4DefaultGateway.NextHop}},@{Name="DnsServer";Expression={$_.DnsServer.ServerAddresses}}'
        Invoke-BoundedDiagnostic "$Phase-defaultRoutes" 'Get-NetRoute -AddressFamily IPv4 | Where-Object DestinationPrefix -eq "0.0.0.0/0" | Select-Object InterfaceAlias,InterfaceIndex,NextHop,RouteMetric,ifMetric'
        Invoke-BoundedDiagnostic "$Phase-dns" 'Get-DnsClientServerAddress | Select-Object InterfaceAlias,InterfaceIndex,AddressFamily,ServerAddresses'
    )
    [pscustomobject]@{
        timestamp = (Get-Date).ToString('o')
        status = if (@($diagnostics | Where-Object status -eq 'TIMEOUT').Count -gt 0) { 'TIMEOUT' } elseif (@($diagnostics | Where-Object status -ne 'PASS').Count -gt 0) { 'PARTIAL' } else { 'PASS' }
        diagnostics = $diagnostics
        processes = @(Get-Process Happ,xray,'sing-box',winws2,Unbound -ErrorAction SilentlyContinue | Select-Object ProcessName,Id)
    }
}
function Get-WebProbeTargets {
    [ordered]@{
        Cloudflare='https://www.cloudflare.com/'
        YouTube='https://www.youtube.com/'
        Discord='https://discord.com/'
        Steam='https://store.steampowered.com/'
    }
}

# Runs in a fresh, no-profile Windows PowerShell process for each URL and phase.
# This isolates ServicePoint pools and TLS policy from both the baseline and the worker.
function Invoke-DotNetWebProbe {
    param([uri]$Url, [string]$UserAgent)
    $ErrorActionPreference = 'Stop'
    $watch = [Diagnostics.Stopwatch]::StartNew()
    $defaultProtocol = [Net.ServicePointManager]::SecurityProtocol
    # Some 5.1 installations still start with Ssl3,Tls. Preserve OS negotiation
    # on modern installations; never opt into legacy protocols or override trust.
    if ([int]$defaultProtocol -ne 0) {
        $legacy = [Net.SecurityProtocolType]::Ssl3 -bor [Net.SecurityProtocolType]::Tls -bor [Net.SecurityProtocolType]::Tls11
        $modern = [int]$defaultProtocol -band (-bnot [int]$legacy)
        if (-not $modern) { $modern = [Net.SecurityProtocolType]::Tls12 }
        [Net.ServicePointManager]::SecurityProtocol = $modern
    }
    $result = [ordered]@{
        defaultTlsPolicy=$defaultProtocol.ToString(); tlsPolicy=[Net.ServicePointManager]::SecurityProtocol.ToString()
        httpStatus=$null; effectiveUrl=$null; elapsedMs=$null; error=$null; webStatus=$null; socketError=$null
    }
    try {
        for ($hop = 0; $hop -le 5; $hop++) {
            if ($Url.Scheme -ne 'https') { throw 'INSECURE_REDIRECT' }
            $remaining = 10000 - [int]$watch.ElapsedMilliseconds
            if ($remaining -le 0) { throw 'PROBE_TIMEOUT' }
            $result.effectiveUrl = $Url.GetLeftPart([UriPartial]::Path)
            $request = [Net.HttpWebRequest]::Create($Url)
            $request.Proxy = $null
            $request.KeepAlive = $false
            $request.CachePolicy = [Net.Cache.RequestCachePolicy]::new([Net.Cache.RequestCacheLevel]::BypassCache)
            $request.Timeout = $remaining
            $request.ReadWriteTimeout = $remaining
            $request.AllowAutoRedirect = $false
            $request.UserAgent = $UserAgent
            $response = $request.GetResponse()
            try {
                $result.httpStatus = [int]$response.StatusCode
                if ($result.httpStatus -notin 301,302,303,307,308) { break }
                if ($hop -eq 5) { throw 'REDIRECT_LIMIT' }
                $location = $response.Headers['Location']
                if (-not $location) { throw 'REDIRECT_LOCATION_MISSING' }
                $Url = [uri]::new($Url, $location)
                $result.httpStatus = $null
            } finally { $response.Close() }
        }
    } catch {
        for ($cause = $_.Exception; $cause; $cause = $cause.InnerException) {
            $result.error = $cause.Message
            if ($cause -is [Net.WebException]) {
                $result.webStatus = $cause.Status.ToString()
                if ($cause.Response) {
                    $result.httpStatus = [int]$cause.Response.StatusCode
                    $cause.Response.Close()
                }
            }
            if ($cause -is [Net.Sockets.SocketException]) { $result.socketError = $cause.NativeErrorCode }
        }
    }
    $result.elapsedMs = $watch.ElapsedMilliseconds
    [pscustomobject]$result
}

function Get-WebProbeResult($Name, $Url, $UserAgent, $DotNet, $Curl) {
    $result = [ordered]@{
        name=$Name; url=$Url; userAgent=$UserAgent; client='HttpWebRequest'; ok=$false
        httpStatus=$null; elapsedMs=$null; error=$null; dotnet=$DotNet; curl=$Curl
    }
    if ($DotNet.error) { $result.error = $DotNet.error }
    elseif ($DotNet.timedOut) { $result.error = 'PROCESS_TIMEOUT' }
    elseif ($DotNet.exitCode -ne 0) { $result.error = "PROCESS_EXIT_$($DotNet.exitCode)" }
    else {
        try {
            $evidence = [IO.File]::ReadAllText($DotNet.stdout) | ConvertFrom-Json -ErrorAction Stop
            $result.dotnet | Add-Member -NotePropertyName evidence -NotePropertyValue $evidence
            $result.httpStatus = $evidence.httpStatus
            $result.elapsedMs = $evidence.elapsedMs
            $result.error = $evidence.error
            if ($null -eq $evidence -or $evidence -is [array] -or $null -eq $evidence.elapsedMs) {
                $result.error = 'INVALID_PROBE_OUTPUT'
            } elseif (-not $result.error -and $evidence.httpStatus -is [int] -and $evidence.httpStatus -ge 200 -and $evidence.httpStatus -lt 300) {
                $result.ok = $true
            } elseif (-not $result.error) { $result.error = "HTTP_$($result.httpStatus)" }
        } catch { $result.error = 'INVALID_PROBE_OUTPUT' }
    }
    [pscustomobject]$result
}

function Get-CurlProbeResult($Capture) {
    $code = $null
    $fields = @()
    $failure = $null
    if ($Capture.timedOut) { $failure = 'PROCESS_TIMEOUT' }
    else {
        $fields = [IO.File]::ReadAllText($Capture.stdout).Trim() -split "`t"
        if ($fields[0] -match '^[1-5]\d\d$') { $code = [int]$fields[0] }
        if ($Capture.exitCode -ne 0) { $failure = "CURL_EXIT_$($Capture.exitCode)" }
        elseif (-not $code) { $failure = 'INVALID_CURL_OUTPUT' }
        elseif ($code -lt 200 -or $code -ge 300) { $failure = "HTTP_$code" }
    }
    $Capture | Add-Member -NotePropertyMembers @{
        httpStatus=$code; totalSeconds=$fields[1]; remoteIp=$fields[2]; ok=($null -eq $failure); error=$failure
    }
    return $Capture
}

function Start-DotNetWebProbe([string]$Name, [string]$Url, [string]$UserAgent) {
    $command = "& { ${function:Invoke-DotNetWebProbe} } '$Url' '$UserAgent' | ConvertTo-Json -Compress"
    $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($command))
    Start-HarnessCapture $Name "$PSHOME\powershell.exe" @('-NoProfile','-NonInteractive','-EncodedCommand',$encoded)
}

function Invoke-WebProbes([ValidateSet('baseline','recommended')] [string]$Phase) {
    $targets = Get-WebProbeTargets
    $agent = "UnboundAcceptance/$candidateVersion"
    $curl = Join-Path $env:SystemRoot 'System32\curl.exe'
    $hasCurl = Test-Path -LiteralPath $curl -PathType Leaf
    $requests = @{}
    $comparisons = @{}
    # A single outer deadline includes DNS, certificate checks and startup. Do
    # not let four serial timeouts consume the 45-second Recommended lifetime.
    $watch = [Diagnostics.Stopwatch]::StartNew()
    foreach ($name in $targets.Keys) {
        $url = $targets[$name]
        try { $requests[$name] = Start-DotNetWebProbe "$Phase-$name-dotnet" $url $agent }
        catch { $requests[$name] = @{ error=$_.Exception.Message } }
        if ($hasCurl) {
            # -q must be first: do not inherit .curlrc (including --insecure).
            $arguments = @('-q','--silent','--show-error','--noproxy','*','--proto','=https','--location','--max-redirs','5',
                           '--max-time','10','--user-agent',$agent,'--output','NUL','--write-out','%{http_code}\t%{time_total}\t%{remote_ip}',$url)
            try { $comparisons[$name] = Start-HarnessCapture "$Phase-$name-curl" $curl $arguments }
            catch { $comparisons[$name] = @{ error=$_.Exception.Message } }
        }
    }
    foreach ($name in $targets.Keys) {
        $dotnet = $requests[$name]
        if ($dotnet.process) {
            $dotnet = Complete-HarnessCapture $dotnet ([Math]::Max(0, 18000 - [int]$watch.ElapsedMilliseconds))
        }
        $comparison = $comparisons[$name]
        if (-not $hasCurl) { $comparison = @{ error='CURL_UNAVAILABLE' } }
        elseif ($comparison.process) {
            $comparison = Complete-HarnessCapture $comparison ([Math]::Max(0, 18000 - [int]$watch.ElapsedMilliseconds))
            $comparison = Get-CurlProbeResult $comparison
        }
        Get-WebProbeResult $name $targets[$name] $agent $dotnet $comparison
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
    if ($Run.ownedAcrossProbes -isnot [bool] -or -not $Run.ownedAcrossProbes -or @($Run.activeState.processes | Where-Object { $_.ProcessName -eq 'winws2' }).Count -ne 1) {
        return [pscustomobject]@{ name='RECOMMENDED_FIELD'; status='FAIL'; error='WINWS2_OWNERSHIP_INVALID'; at=(Get-Date).ToString('o') }
    }
    $pending = Get-WebProbeTargets
    foreach ($probe in $Run.probes) {
        if (-not $probe.name -or -not $pending.Contains($probe.name) -or $probe.url -cne $pending[$probe.name] -or
            $probe.client -cne 'HttpWebRequest' -or $probe.ok -isnot [bool] -or -not $probe.ok -or $probe.error -or
            $probe.httpStatus -isnot [int] -or $probe.httpStatus -lt 200 -or $probe.httpStatus -ge 300) {
            return [pscustomobject]@{ name='RECOMMENDED_FIELD'; status='FAIL'; error='WEB_PROBE_FAILED'; at=(Get-Date).ToString('o') }
        }
        $pending.Remove($probe.name)
    }
    if ($pending.Count) {
        return [pscustomobject]@{ name='RECOMMENDED_FIELD'; status='FAIL'; error='WEB_PROBE_FAILED'; at=(Get-Date).ToString('o') }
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
    $watch = [Diagnostics.Stopwatch]::StartNew()
    $process = Register-HarnessProcess (Start-Process -FilePath $FilePath -ArgumentList '--cli','--profile','rec',"--run-duration=$($ProfileSeconds)s" -PassThru -RedirectStandardOutput $stdout -RedirectStandardError $stderr)
    Start-Sleep -Seconds ([Math]::Min(10, $ProfileSeconds))
    # Network diagnostics can take 4 x 15s. Sample only live process ownership
    # inside the measurement window, keeping the full clean and cleanup snapshots.
    $owners = @(Get-Process winws2 -ErrorAction SilentlyContinue)
    $activeState = [pscustomobject]@{ timestamp=(Get-Date).ToString('o'); processes=@($owners | Select-Object ProcessName,Id) }
    $owned = -not $process.HasExited -and $owners.Count -eq 1 -and $owners[0].Id -in @(Get-ProcessTreeIds $process.Id)
    $probes = @()
    if ($owned) {
        $null = $owners[0].Handle
        Write-ProgressLine "  - Running web probes (Cloudflare, YouTube, Discord, Steam)..."
        $probes = @(Invoke-WebProbes 'recommended')
        $after = @(Get-Process winws2 -ErrorAction SilentlyContinue)
        $owned = -not $process.HasExited -and -not $owners[0].HasExited -and $after.Count -eq 1 -and
            $after[0].Id -eq $owners[0].Id -and $owners[0].Id -in @(Get-ProcessTreeIds $process.Id)
    }
    foreach ($pr in $probes) {
        $pStatus = if ($pr.ok) { "OK ($($pr.httpStatus), $($pr.elapsedMs)ms)" } else { "FAIL ($($pr.error))" }
        Write-ProgressLine "    * $($pr.name): .NET $pStatus; curl HTTP=$($pr.curl.httpStatus) exit=$($pr.curl.exitCode) $($pr.curl.error)"
    }
    Write-ProgressLine "  - Waiting for profile to finish run duration..."
    $timedOut = -not $process.WaitForExit([Math]::Max(0, ($ProfileSeconds + 35) * 1000 - [int]$watch.ElapsedMilliseconds))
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

function Invoke-LauncherSmoke([string]$LauncherPath) {
    $name = Split-Path $LauncherPath -Leaf
    Write-ProgressLine "  [Launcher] Testing: $name"
    $spec = Get-LauncherSmokeSpec $LauncherPath $bundle $AutoTuneSeconds
    $captured = Invoke-Captured $name $env:ComSpec $spec.arguments $spec.timeoutSeconds $spec.stdin
    $failure = Test-LauncherSmokeResult $LauncherPath $spec $captured
    $remaining = @(Get-Process Unbound,winws2 -ErrorAction SilentlyContinue | Select-Object ProcessName,Id)
    if ($remaining.Count -and -not $failure) { $failure = 'LAUNCHER_PROCESSES_REMAIN' }
    [pscustomobject]@{
        name=$name; started=($null -eq $failure); failure=$failure; remaining=$remaining
        timedOut=$captured.timedOut; launcherExitCode=$captured.exitCode; stdout=$captured.stdout; stderr=$captured.stderr
    }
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
    if (-not $admin) { throw 'Run this harness elevated. It never changes Happ, routes, DNS, or proxy settings.' }
    $exe = Join-Path $CandidateDirectory 'Unbound.exe'
    $env:APPDATA = Join-Path $bundle 'appdata'
    Assert-WindowsExecutable $CandidateDirectory $candidate
    $results.bundleHashVerification = 'PASS'
    $results.executableSha256 = $candidate.exe_sha256
    $results.executableVersion = $candidate.version
    $results.archiveSha256 = if ($ArchivePath -and (Test-Path $ArchivePath -PathType Leaf)) { (Get-FileHash $ArchivePath -Algorithm SHA256).Hash } else { $null }
    $results.preCleanSnapshot = Get-NetworkSnapshot 'preclean'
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
    $results.cleanNetworkSnapshot = Get-NetworkSnapshot 'clean'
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
    $results.cleanWebBaseline = @(Invoke-WebProbes 'baseline')
    Save-Results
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
    Save-Results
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
            if (-not (Test-Path -LiteralPath $path -PathType Leaf)) {
                [pscustomobject]@{ name=$launcher; started=$false; failure='MISSING' }
                break
            }
            $record = Invoke-LauncherSmoke $path
            $record
            if (-not $record.started) { break }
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
    $results.cleanupSnapshot = Get-NetworkSnapshot 'cleanup'
    $cleanupProcesses = @($results.cleanupSnapshot.processes | Where-Object { $_.ProcessName -in 'Unbound','winws2' }).Count
    $remaining = $results.ownedChildrenAliveAfterCleanup + $cleanupProcesses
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
