#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)] [string]$ArchivePath,
    [Parameter(Mandatory)] [string]$OutputRoot,
    [Parameter(Mandatory)] [ValidatePattern('^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.+-]+)?\z')] [string]$ExpectedVersion,
    [Parameter(Mandatory)] [ValidatePattern('^(?:[0-9a-f]{40}|[0-9a-f]{64})\z')] [string]$ExpectedCommit,
    [Parameter(Mandatory)] [ValidatePattern('^[0-9a-fA-F]{64}\z')] [string]$ExpectedArchiveSHA256,
    [ValidateRange(5, 60)] [int]$DiagnosticTimeoutSeconds = 15,
    [ValidateRange(30, 1800)] [int]$AutoTuneTimeoutSeconds = 600
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
. (Join-Path $PSScriptRoot 'windows_bundle_check.ps1')
$archive = (Resolve-Path -LiteralPath $ArchivePath -ErrorAction Stop).Path
$bundle = Join-Path $OutputRoot "published-v$ExpectedVersion-$(Get-Date -Format 'yyyyMMdd-HHmmss')-$([guid]::NewGuid().ToString('N'))"
New-Item -ItemType Directory -Force -Path $bundle | Out-Null
$commandDirectory = Join-Path $bundle 'commands'
New-Item -ItemType Directory -Force -Path $commandDirectory | Out-Null
$resultPath = Join-Path $bundle 'result.json'
$extract = Join-Path $bundle 'artifact'
$results = [ordered]@{ version=$ExpectedVersion; commit=$ExpectedCommit; archive=$archive; started_at=(Get-Date).ToString('o'); diagnostic_snapshot=[ordered]@{status='NOT_RUN'; commands=@()}; stages=[ordered]@{}; commands=@(); verdict='RUNNING' }

function Save-Result { $results | ConvertTo-Json -Depth 12 | Set-Content "$resultPath.tmp" -Encoding utf8; Move-Item "$resultPath.tmp" $resultPath -Force }
function Set-Stage([string]$Name, [ValidateSet('PASS','FAIL','TIMEOUT','NOT_APPLICABLE')] [string]$Status, [string]$Detail) { $results.stages[$Name] = [ordered]@{status=$Status; detail=$Detail; at=(Get-Date).ToString('o')}; Save-Result }
function Stop-Tree([Diagnostics.Process]$Process) {
    if ($Process.HasExited) { return $true }
    & "$env:SystemRoot\System32\taskkill.exe" /F /T /PID $Process.Id *> $null
    return ($LASTEXITCODE -eq 0 -and $Process.WaitForExit(10000))
}
function Invoke-BoundedCommand([string]$Name, [string]$FilePath, [string[]]$Arguments, [int]$TimeoutSeconds) {
    $safe = ($Name -replace '[^A-Za-z0-9_.-]', '_'); $stdout = Join-Path $commandDirectory "$safe.stdout.log"; $stderr = Join-Path $commandDirectory "$safe.stderr.log"
    $started = Get-Date; $process = Start-Process -FilePath $FilePath -ArgumentList $Arguments -PassThru -RedirectStandardOutput $stdout -RedirectStandardError $stderr
    # Keep the real exit status available after WaitForExit on Windows PowerShell 5.1.
    $null = $process.Handle
    $timedOut = -not $process.WaitForExit($TimeoutSeconds * 1000); $cleanup = $true; $exitCode = $null
    if ($timedOut) { $cleanup = Stop-Tree $process } else { $process.WaitForExit(); $exitCode = $process.ExitCode }
    $record = [ordered]@{name=$Name; file=$FilePath; arguments=$Arguments; started_at=$started.ToString('o'); finished_at=(Get-Date).ToString('o'); process_id=$process.Id; timeout_seconds=$TimeoutSeconds; timed_out=$timedOut; exit_code=$exitCode; stdout=$stdout; stderr=$stderr; cleanup_succeeded=$cleanup}
    $results.commands += [pscustomobject]$record
    Save-Result
    if (-not $cleanup) { throw "Tracked process cleanup failed: $Name" }
    return [pscustomobject]$record
}
function Test-CleanDataPlane {
    $names = @('Unbound','winws2','Happ','xray','sing-box')
    $running = @(Get-Process -Name $names -ErrorAction SilentlyContinue | Select-Object ProcessName,Id)
    $proxy = Get-ItemProperty 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings' -ErrorAction Stop
    $proxyProperty = $proxy.PSObject.Properties['ProxyEnable']
    $proxyEnabled = $null -ne $proxyProperty -and [bool]$proxyProperty.Value
    $envProxy = @(Get-ChildItem Env: | Where-Object { $_.Name -in 'HTTP_PROXY','HTTPS_PROXY','ALL_PROXY' -and $_.Value } | Select-Object -ExpandProperty Name)
    $pac = $proxy.PSObject.Properties['AutoConfigURL']
    $hasPac = $null -ne $pac -and [bool]$pac.Value
    return [pscustomobject]@{clean=($running.Count -eq 0 -and -not $proxyEnabled -and -not $hasPac -and -not $envProxy.Count); running=$running; proxy_enabled=$proxyEnabled; pac=$hasPac; proxy_variables=$envProxy}
}
function Invoke-Diagnostic([string]$Name, [string]$Command) {
    $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes("`$ErrorActionPreference='Stop'; & { $Command } | ConvertTo-Json -Depth 6 -Compress"))
    $result = Invoke-BoundedCommand "diagnostic-$Name" 'powershell.exe' @('-NoProfile','-NonInteractive','-EncodedCommand',$encoded) $DiagnosticTimeoutSeconds
    return [pscustomobject]@{name=$Name; status=if($result.timed_out){'TIMEOUT'}elseif($result.exit_code -eq 0){'PASS'}else{'PARTIAL'}; command=$result}
}
function Test-CommandStage([string]$Stage, [string]$Name, [string]$Exe, [string[]]$Arguments, [int]$Timeout) {
    $command = Invoke-BoundedCommand $Name $Exe $Arguments $Timeout
    if ($command.timed_out) { Set-Stage $Stage 'TIMEOUT' "command timed out; stdout=$($command.stdout); stderr=$($command.stderr)"; return $false }
    if ($command.exit_code -ne 0) { Set-Stage $Stage 'FAIL' "exit=$($command.exit_code); stdout=$($command.stdout); stderr=$($command.stderr)"; return $false }
    Set-Stage $Stage 'PASS' "exit=0; stdout=$($command.stdout); stderr=$($command.stderr)"; return $true
}

$previousAppData = $env:APPDATA
$runtimeBefore = $null
try {
    Expand-VerifiedWindowsBundle $archive $extract $ExpectedArchiveSHA256
    $results.archive_sha256 = $ExpectedArchiveSHA256
    $candidate = Assert-WindowsBundle $extract -Version $ExpectedVersion -Commit $ExpectedCommit
    $exe = Join-Path $extract 'Unbound.exe'
    $env:APPDATA = Join-Path $bundle 'appdata'
    Assert-WindowsExecutable $extract $candidate
    Set-Stage ARTIFACT_IDENTITY 'PASS' ($candidate.identity | ConvertTo-Json -Compress)
    $clean = Test-CleanDataPlane
    Set-Stage CLEAN_DATA_PLANE $(if($clean.clean){'PASS'}else{'FAIL'}) ($clean | ConvertTo-Json -Compress)
    if (-not $clean.clean) { throw 'Existing process or proxy configuration. No network tests started.' }
    $diagnostics = @(
        Invoke-Diagnostic 'adapters' 'Get-NetAdapter | Select-Object Name,Status,ifIndex'
        Invoke-Diagnostic 'ip_configuration' 'Get-NetIPConfiguration | Select-Object InterfaceAlias,InterfaceIndex'
        Invoke-Diagnostic 'routes' "Get-NetRoute -AddressFamily IPv4 | Where-Object DestinationPrefix -eq '0.0.0.0/0' | Select-Object InterfaceAlias,NextHop"
        Invoke-Diagnostic 'dns' 'Get-DnsClientServerAddress | Select-Object InterfaceAlias,InterfaceIndex,AddressFamily,ServerAddresses'
    )
    $results.diagnostic_snapshot.commands = $diagnostics; $results.diagnostic_snapshot.status = if(@($diagnostics | Where-Object status -eq 'TIMEOUT').Count){'TIMEOUT'}elseif(@($diagnostics | Where-Object status -ne 'PASS').Count){'PARTIAL'}else{'PASS'}; Save-Result
    $runtimeBefore = Get-WindowsRuntimeSnapshot
    if (-not (Test-CommandStage KERNEL_ACCEPTANCE 'kernel' $exe @('--acceptance-test') 120)) { throw 'Kernel acceptance failed.' }
    foreach ($profile in 'rec','universal') {
        $record = Invoke-BoundedCommand "profile-$profile" $exe @('--cli','--profile',$profile,'--run-duration=20s') 75
        if ($record.timed_out -or $record.exit_code -ne 0 -or (Get-Process winws2 -ErrorAction SilentlyContinue)) {
            throw "Profile lifecycle failed: $profile"
        }
    }
    Set-Stage PROFILE_LIFECYCLE 'PASS' 'Recommended and Universal bounded lifecycle records retained.'
    $recommended=Invoke-BoundedCommand 'recommended-smoke' $exe @('--cli','--profile','rec','--run-duration=30s') 90; Set-Stage RECOMMENDED_SMOKE $(if(!$recommended.timed_out -and $recommended.exit_code -eq 0){'PASS'}elseif($recommended.timed_out){'TIMEOUT'}else{'FAIL'}) "stdout=$($recommended.stdout); stderr=$($recommended.stderr)"
    if ($results.stages.RECOMMENDED_SMOKE.status -ne 'PASS') { throw 'Recommended smoke failed.' }
    $probe = Invoke-BoundedCommand 'tls' $exe @('--test') 120
    $tls = Get-TlsProbeStage $probe.exit_code $probe.timed_out $probe.stdout
    Set-Stage $tls.name $tls.status ($tls | ConvertTo-Json -Compress)
    if ($tls.status -ne 'PASS') { throw "TLS report failed: $($tls.error)" }
    $autotune = Invoke-BoundedCommand 'autotune' $exe @('--cli','--autotune','--run-duration=20s') $AutoTuneTimeoutSeconds
    $autoError = Test-AutoTuneTerminalResult ([pscustomobject]@{timedOut=$autotune.timed_out; exitCode=$autotune.exit_code; stdout=$autotune.stdout})
    Set-Stage AUTOTUNE $(if($autotune.timed_out){'TIMEOUT'}elseif($autoError){'FAIL'}else{'PASS'}) "$autoError stdout=$($autotune.stdout); stderr=$($autotune.stderr)"
    if ($autoError) { throw $autoError }
    $launcherPatterns = [ordered]@{
        'general_recommended.cmd' = 'Engine started successfully'
        'general_autotune.cmd' = 'AUTOTUNE'
        'general_universal.cmd' = 'Engine started successfully'
        'general_alt1_multisplit.cmd' = 'Engine started successfully'
        'general_alt2_fake_tls.cmd' = 'Engine started successfully'
        'service_control.cmd' = 'Control'
    }
    $launcherOK = $true
    foreach ($launcherName in $launcherPatterns.Keys) {
        $launcher = Join-Path $extract $launcherName
        if (-not (Test-Path $launcher -PathType Leaf)) { $launcherOK = $false; continue }
        $record = Invoke-BoundedCommand "launcher-$([IO.Path]::GetFileNameWithoutExtension($launcherName))" $env:ComSpec @('/d','/c',("`"$launcher`"")) 20
        $output = if (Test-Path $record.stdout) { Get-Content $record.stdout -Raw } else { '' }
        $started = $output -match [regex]::Escape($launcherPatterns[$launcherName])
        if (-not $started -or -not $record.cleanup_succeeded -or (-not $record.timed_out -and $record.exit_code -ne 0)) { $launcherOK = $false }
        if (Get-Process Unbound,winws2 -ErrorAction SilentlyContinue) { throw 'Unexpected process after launcher smoke; manual inspection required.' }
    }
    Set-Stage LAUNCHERS $(if($launcherOK){'PASS'}else{'FAIL'}) 'Individual launcher records retained; bounded long-running launchers are terminated after startup evidence.'
} catch {
    $results.harness_error = $_.Exception.Message
    foreach ($stage in 'ARTIFACT_IDENTITY','CLEAN_DATA_PLANE','KERNEL_ACCEPTANCE','PROFILE_LIFECYCLE','RECOMMENDED_SMOKE','TLS_PROBE_OUTPUT','AUTOTUNE','LAUNCHERS') {
        if (-not $results.stages.Contains($stage)) { Set-Stage $stage 'FAIL' "harness error: $($results.harness_error)" }
    }
} finally {
    $env:APPDATA = $previousAppData
    $left = @(Get-Process Unbound,winws2 -ErrorAction SilentlyContinue | Select-Object ProcessName,Id)
    $failedCleanup = @($results.commands | Where-Object { -not $_.cleanup_succeeded })
    $cleanup = Get-WindowsCleanupStage $runtimeBefore $left.Count
    if ($failedCleanup.Count) { $cleanup.status='FAIL'; $cleanup.error='TRACKED_CLEANUP_FAILED' }
    $results.stages.CLEANUP = $cleanup
    $results.verdict = if ($results.Contains('harness_error') -or @($results.stages.Values | Where-Object { $_.status -ne 'PASS' }).Count) { 'FAIL' } else { 'PASS' }
    $results.finished_at=(Get-Date).ToString('o')
    Save-Result
}
if($results.verdict -ne 'PASS'){exit 1}
