#Requires -Version 5.1
[CmdletBinding()]
param(
    [Parameter(Mandatory)] [string]$CandidateDirectory,
    [Parameter(Mandatory)] [string]$CandidateCommit,
    [Parameter(Mandatory)] [string]$ArchivePath,
    [ValidateRange(5, 300)] [int]$HandshakeTimeoutSeconds = 45
)

$ErrorActionPreference = 'Stop'
$CandidateDirectory = (Resolve-Path $CandidateDirectory -ErrorAction Stop).Path
$ArchivePath = (Resolve-Path $ArchivePath -ErrorAction Stop).Path
$worker = Join-Path $CandidateDirectory 'run_privileged_preflight.ps1'
if (-not (Test-Path $worker -PathType Leaf)) { throw "Worker missing: $worker" }

$acceptanceRoot = Join-Path ([Environment]::GetFolderPath('MyDocuments')) 'UnboundAcceptance'
$bundle = Join-Path $acceptanceRoot "preflight-$(Get-Date -Format 'yyyyMMdd-HHmmss')-$([Guid]::NewGuid().ToString('N'))"
New-Item -ItemType Directory -Force -Path $bundle | Out-Null
. (Join-Path $PSScriptRoot 'windows_bundle_check.ps1')
$expectedHash = (Assert-WindowsBundle $CandidateDirectory -QA -Commit $CandidateCommit).exe_sha256
$arguments = @(
    '-NoProfile', '-ExecutionPolicy', 'Bypass',
    '-File', "`"$worker`"",
    '-CandidateDirectory', "`"$CandidateDirectory`"",
    '-CandidateCommit', $CandidateCommit,
    '-ArchivePath', "`"$ArchivePath`"",
    '-BundleDirectory', "`"$bundle`""
)
try {
    $process = Start-Process -FilePath powershell.exe -Verb RunAs -WorkingDirectory $CandidateDirectory -ArgumentList $arguments -PassThru -ErrorAction Stop
} catch {
    throw "UAC_SHELLEXECUTE_FAILED: $($_.Exception.Message)"
}
if ($null -eq $process) { throw 'UAC_SHELLEXECUTE_FAILED: elevated preflight controller did not start.' }
$null = $process.Handle
Write-Output "UAC_REQUEST_ISSUED processId=$($process.Id) bundle=$bundle"

$readyPath = Join-Path $bundle 'elevated-ready.json'
$deadline = (Get-Date).AddSeconds($HandshakeTimeoutSeconds)
do {
    if (Test-Path $readyPath -PathType Leaf) {
        try {
            $ready = Get-Content $readyPath -Raw | ConvertFrom-Json -ErrorAction Stop
            $alive = $null -ne (Get-Process -Id $ready.pid -ErrorAction SilentlyContinue)
            if ($ready.admin -eq $true -and $alive -and $ready.candidate_commit -eq $CandidateCommit -and $ready.candidate_exe_sha256 -eq $expectedHash) {
                Write-Output "ELEVATED_HANDSHAKE_VERIFIED processId=$($ready.pid) bundle=$bundle"
                if (-not $process.WaitForExit(1800000)) { throw 'ELEVATED_PREFLIGHT_TIMEOUT' }
                $process.Refresh()
                $resultPath = Join-Path $bundle 'result.json'
                if ($process.ExitCode -ne 0 -or -not (Test-Path $resultPath -PathType Leaf)) { throw "ELEVATED_PREFLIGHT_FAILED: exitCode=$($process.ExitCode) bundle=$bundle" }
                $result = Get-Content $resultPath -Raw | ConvertFrom-Json -ErrorAction Stop
                if ($result.stages -and (@($result.stages | Where-Object { $_.status -ne 'PASS' }).Count -eq 0)) {
                    Write-Output "PRIVILEGED_PREFLIGHT_VERIFIED bundle=$bundle"
                    exit 0
                }
                throw "ELEVATED_PREFLIGHT_FAILED: result=$resultPath"
            }
            throw 'ELEVATED_HANDSHAKE_IDENTITY_MISMATCH'
        } catch {
            throw "ELEVATED_HANDSHAKE_OR_PREFLIGHT_FAILED: $($_.Exception.Message)"
        }
    }
    Start-Sleep -Milliseconds 250
} while ((Get-Date) -lt $deadline)
$childState = if ($process.HasExited) { "exited:$($process.ExitCode)" } else { 'running_without_handshake' }
throw "ELEVATED_HANDSHAKE_TIMEOUT: processId=$($process.Id) state=$childState readyPath=$readyPath"
