# UNBOUND Controlled Network Validation Script (No Xray VPN)
# Usage: powershell -ExecutionPolicy Bypass -File .\scripts\windows\validate-network-without-vpn.ps1

param(
    [string]$ExePath,
    [string]$ReportPath = (Join-Path ([Environment]::GetFolderPath('MyDocuments')) 'windows-network-validation-report.json'),
    [string]$ProfileName = "Recommended (hostfakesplit)"
)

$candidatePath = Join-Path $PSScriptRoot 'CANDIDATE.json'
$packaged = Test-Path -LiteralPath $candidatePath -PathType Leaf
if (-not $ExePath) {
    $ExePath = if ($packaged) { Join-Path $PSScriptRoot 'Unbound.exe' } else { Join-Path $PSScriptRoot '..\..\build\bin\Unbound.exe' }
}
if (-not (Test-Path -LiteralPath $ExePath -PathType Leaf)) { throw "Missing validation binary: $ExePath" }

$ErrorActionPreference = "Stop"
if ($packaged) {
    . (Join-Path $PSScriptRoot 'windows_bundle_check.ps1')
    $candidate = Assert-WindowsBundle $PSScriptRoot -QA
    if ((Resolve-Path -LiteralPath $ExePath).Path -ne (Join-Path $PSScriptRoot 'Unbound.exe')) { throw 'QA executable override is not permitted.' }
    Assert-WindowsExecutable $PSScriptRoot $candidate
}
if ($ProfileName -eq 'Custom Profile' -or $ProfileName -match '["\r\n]') { throw 'Select a built-in profile for elevated validation.' }

$Targets = @(
    @{ Name = "YouTube"; URL = "https://www.youtube.com" },
    @{ Name = "Discord"; URL = "https://discord.com" },
    @{ Name = "Instagram"; URL = "https://www.instagram.com" },
    @{ Name = "Cloudflare"; URL = "https://www.cloudflare.com" },
    @{ Name = "Ozon"; URL = "https://www.ozon.ru" }
)

function Probe-Targets {
    $results = @()
    foreach ($target in $Targets) {
        $sw = [System.Diagnostics.Stopwatch]::StartNew()
        $status = "FAIL"
        $statusCode = 0
        $errMessage = ""
        try {
            $req = [System.Net.HttpWebRequest]::Create($target.URL)
            $req.Timeout = 4000
            $req.ReadWriteTimeout = 4000
            $req.KeepAlive = $false
            $req.AllowAutoRedirect = $true
            $req.MaximumAutomaticRedirections = 5
            $req.UserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/120.0.0.0"
            $req.Method = "GET"
            $resp = $req.GetResponse()
            $statusCode = [int]$resp.StatusCode
            if ($statusCode -ge 200 -and $statusCode -lt 400) {
                $status = "OK"
            }
            $resp.Close()
        } catch {
            $errMessage = $_.Exception.Message
            if ($_.Exception.Response) {
                $statusCode = [int]$_.Exception.Response.StatusCode
            }
        }
        $sw.Stop()
        $results += [PSCustomObject]@{
            Name       = $target.Name
            URL        = $target.URL
            Status     = $status
            StatusCode = $statusCode
            LatencyMs  = $sw.ElapsedMilliseconds
            Error      = $errMessage
        }
    }
    return $results
}

function Get-SystemState {
    $winwsProc = Get-Process -Name winws2 -ErrorAction SilentlyContinue
    $unboundProc = Get-Process -Name Unbound -ErrorAction SilentlyContinue
    $driver = Get-Service -Name WinDivert -ErrorAction SilentlyContinue

    return [PSCustomObject]@{
        Timestamp     = (Get-Date).ToString("o")
        WinwsActive   = ($winwsProc -ne $null)
        WinwsPIDs     = if ($winwsProc) { ($winwsProc | Select-Object -ExpandProperty Id) -join ", " } else { "" }
        UnboundActive = ($unboundProc -ne $null)
        UnboundPIDs   = if ($unboundProc) { ($unboundProc | Select-Object -ExpandProperty Id) -join ", " } else { "" }
        WinDivertState= if ($driver) { $driver.Status.ToString() } else { "NotLoaded" }
    }
}

Write-Host "==========================================================" -ForegroundColor Cyan
Write-Host " 🚀 UNBOUND Autonomous Controlled Network Validation Suite " -ForegroundColor Cyan
Write-Host "==========================================================" -ForegroundColor Cyan
Write-Host "Exe Path: $ExePath"
Write-Host "Profile:  $ProfileName"
Write-Host "Report:   $ReportPath"
Write-Host "==========================================================" -ForegroundColor Cyan

$ReportData = [ordered]@{
    Version   = if ($packaged) { (Get-Content -LiteralPath $candidatePath -Raw | ConvertFrom-Json).version } else { (Get-Content -LiteralPath (Join-Path $PSScriptRoot '..\..\wails.json') -Raw | ConvertFrom-Json).info.productVersion }
    StartTime = (Get-Date).ToString("o")
    Phases    = @{}
}

function Measure-WithoutEngine([string]$Label) {
    $state = Get-SystemState
    if ($state.WinwsActive -or $state.UnboundActive) { throw 'Existing engine or application detected. No process was stopped.' }
    return [ordered]@{ Description=$Label; SystemState=$state; Probes=Probe-Targets }
}

$ReportData.Phases['Reference'] = Measure-WithoutEngine 'Initial system route; VPN state unverified'
Read-Host 'Prepare the independent laboratory route manually, then press ENTER'
$ReportData.Phases['Baseline'] = Measure-WithoutEngine 'Current system route; no UNBOUND engine detected'
$unboundJob = Start-Process -FilePath $ExePath -ArgumentList "--cli --profile=`"$ProfileName`" --run-duration=45s" -Verb RunAs -PassThru
$null = $unboundJob.Handle
Start-Sleep -Seconds 5
$stateC = Get-SystemState
if ($unboundJob.HasExited -or -not $stateC.WinwsActive) { throw 'Engine startup not confirmed.' }
$probes = Probe-Targets
$after = Get-SystemState
if ($unboundJob.HasExited -or $after.WinwsPIDs -ne $stateC.WinwsPIDs) { throw 'Engine changed during measurement.' }
$ReportData.Phases['WithEngine'] = [ordered]@{
    Description = 'Engine observed on current route; service functionality and attribution unverified'
    SystemState = $stateC
    Probes = $probes
}
if (-not $unboundJob.WaitForExit(60000) -or $unboundJob.ExitCode -ne 0) { throw 'Engine did not exit cleanly.' }
$ReportData.Phases['PostStop'] = Measure-WithoutEngine 'Current route after process exit'
$ReportData.EndTime = (Get-Date).ToString("o")

# Save JSON Report
$jsonContent = $ReportData | ConvertTo-Json -Depth 5
[System.IO.File]::WriteAllText($ReportPath, $jsonContent)

Write-Host "`n----------------------------------------------------------" -ForegroundColor Green
Write-Host "Validation complete. Report written to $ReportPath" -ForegroundColor Green
