#Requires -Version 5.1
[CmdletBinding()]
param()

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if (-not $admin) { throw 'Run final_acceptance.cmd as Administrator.' }
. (Join-Path $root 'windows_bundle_check.ps1')
$candidate = Assert-WindowsBundle $root -QA
$evidenceRoot = Join-Path ([Environment]::GetFolderPath('MyDocuments')) "UnboundAcceptance\final-v$($candidate.version)-$([Guid]::NewGuid().ToString('N'))"
New-Item -ItemType Directory -Path $evidenceRoot -Force | Out-Null
$preflightBundle = Join-Path $evidenceRoot 'privileged-preflight'
Write-Host '[1/6] PRIVILEGED PREFLIGHT STARTING' -ForegroundColor Cyan
& (Join-Path $root 'run_privileged_preflight.ps1') -CandidateDirectory $root -CandidateCommit $candidate.candidate_commit -ArchivePath $root -BundleDirectory $preflightBundle
if ($LASTEXITCODE -ne 0) { throw "PRIVILEGED_PREFLIGHT_FAILED evidence=$preflightBundle" }
Write-Host 'PRIVILEGED PREFLIGHT PASSED' -ForegroundColor Green
Write-Host 'NOW TURN HAPP OFF' -ForegroundColor Yellow
Write-Host 'DO NOT CLOSE THIS WINDOW' -ForegroundColor Yellow
Write-Host '[6/6] CLEAN-WINDOW ACCEPTANCE STARTING' -ForegroundColor Cyan
& (Join-Path $root 'run_offline_physical_acceptance.ps1') -CandidateDirectory $root -CandidateCommit $candidate.candidate_commit -ArchivePath $root -OutputRoot $evidenceRoot
$exitCode = $LASTEXITCODE
$acceptance = Get-ChildItem $evidenceRoot -Directory | Where-Object { $_.Name -like '*-Acceptance-*' } | Sort-Object LastWriteTime -Descending | Select-Object -First 1
if ($exitCode -eq 0) {
    Write-Host 'ACCEPTANCE PASSED' -ForegroundColor Green
    Write-Host 'CLEANUP COMPLETE' -ForegroundColor Green
    Write-Host 'SAFE TO RE-ENABLE HAPP' -ForegroundColor Green
    exit 0
}
$result = if ($acceptance) { Get-Content (Join-Path $acceptance.FullName 'result.json') -Raw | ConvertFrom-Json } else { $null }
$failed = if ($result) { $result.stages | Where-Object { $_.status -ne 'PASS' } | Select-Object -First 1 -ExpandProperty name }
if (-not $failed) { $failed = 'HARNESS' }
Write-Host 'ACCEPTANCE FAILED' -ForegroundColor Red
Write-Host "Failed stage: $failed" -ForegroundColor Red
if ($result -and @($result.stages | Where-Object { $_.name -eq 'CLEANUP' -and $_.status -eq 'PASS' }).Count -eq 1) {
    Write-Host 'CLEANUP COMPLETE' -ForegroundColor Green
} else {
    Write-Warning 'Cleanup not confirmed. Inspect processes, WinDivert and runtime files.'
}
exit 1
