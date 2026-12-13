#Requires -Version 5.1
# The QA archive must itself be verified against a trusted digest before sourcing scripts.
function Get-WindowsBundleSources([switch]$QA) {
    $files = @{
        'Unbound.exe' = 'build\bin\unbound.exe'
        'CANDIDATE.json' = 'CANDIDATE.json'
        'README.md' = 'README.md'
        'README_RELEASE.txt' = 'README_RELEASE.txt'
        'CHANGELOG.md' = 'CHANGELOG.md'
        'LICENSE' = 'LICENSE'
        'ENGINE_PROVENANCE.json' = 'engine\ENGINE_PROVENANCE.json'
    }
    foreach ($name in 'ZAPRET2_LICENSE.txt','ZAPRET_LICENSE.txt','GOLUA_LICENSE.txt') {
        $files[$name] = "engine\third_party\$name"
    }
    foreach ($name in 'general_recommended.cmd','general_autotune.cmd','general_universal.cmd',
                      'general_alt1_multisplit.cmd','general_alt2_fake_tls.cmd','service_control.cmd') {
        $files[$name] = "scripts\control_windows\$name"
    }
    if ($QA) {
        foreach ($name in 'verify_uac_acceptance.ps1','run_offline_physical_acceptance.ps1',
                          'start_offline_physical_acceptance.ps1','show_offline_acceptance_status.ps1',
                          'run_privileged_preflight.ps1','start_privileged_preflight.ps1',
                          'final_acceptance.ps1','final_acceptance.cmd','run_published_release_acceptance.ps1',
                          'validate-network-without-vpn.ps1','windows_bundle_check.ps1') {
            $files[$name] = "scripts\windows\$name"
        }
    }
    return $files
}

function Assert-WindowsIdentity($Identity, [string]$Version, [string]$Commit) {
    Set-StrictMode -Version Latest
    if ($Version -cnotmatch '^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.+-]+)?\z' -or
        $Commit -cnotmatch '^(?:[0-9a-f]{40}|[0-9a-f]{64})\z' -or
        $Identity.version -isnot [string] -or $Identity.version -cne $Version -or
        $Identity.commit -isnot [string] -or $Identity.commit -cne $Commit -or
        $Identity.dirty -isnot [bool] -or $Identity.dirty -or
        $Identity.channel -isnot [string] -or $Identity.channel -cne 'release' -or
        $Identity.os -isnot [string] -or $Identity.os -cne 'windows' -or
        $Identity.arch -isnot [string] -or $Identity.arch -cne 'amd64') {
        throw 'Windows binary does not have the required release identity.'
    }
}

function Assert-WindowsBundle([string]$Root, [switch]$QA, [string]$Version, [string]$Commit) {
    Set-StrictMode -Version Latest
    $ErrorActionPreference = 'Stop'
    $Root = (Resolve-Path -LiteralPath $Root).Path
    $expected = Get-WindowsBundleSources -QA:$QA
    $manifest = 'BUNDLE_SHA256SUMS.txt'
    $payload = @($expected.Keys)
    $names = $payload + $manifest
    $items = @(Get-ChildItem -LiteralPath $Root -Force)
    if ($items.Count -ne $names.Count) { throw 'Incomplete bundle or unexpected files.' }
    foreach ($item in $items) {
        if ($item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
            [Array]::IndexOf($names, $item.Name) -lt 0) { throw "Unexpected bundle entry: $($item.Name)" }
    }
    $hashes = @{}
    # PowerShell 5.1 can retain a lazy ReadLines handle when a malformed entry throws.
    $manifestPath = Join-Path $Root $manifest
    if ((Get-Item -LiteralPath $manifestPath).Length -gt 65536) { throw 'Oversized bundle manifest.' }
    foreach ($line in [IO.File]::ReadAllLines($manifestPath)) {
        if ($line -cnotmatch '^([0-9a-f]{64})  ([A-Za-z0-9_.-]+)\z') { throw 'Malformed bundle manifest.' }
        $name = $Matches[2]
        if ([Array]::IndexOf($payload, $name) -lt 0 -or $hashes.ContainsKey($name)) {
            throw "Unexpected or duplicate manifest entry: $name"
        }
        $hashes[$name] = $Matches[1]
        if ((Get-FileHash -LiteralPath (Join-Path $Root $name) -Algorithm SHA256).Hash -ne $hashes[$name]) {
            throw "Manifest hash mismatch: $name"
        }
    }
    if ($hashes.Count -ne $expected.Count) { throw 'Incomplete bundle manifest.' }
    $candidate = Get-Content -LiteralPath (Join-Path $Root 'CANDIDATE.json') -Raw | ConvertFrom-Json
    if ($candidate.exe_sha256 -isnot [string] -or $candidate.exe_sha256 -cne $hashes['Unbound.exe'] -or
        $candidate.version -isnot [string] -or $candidate.candidate_commit -isnot [string] -or
        ($Version -and $candidate.version -cne $Version) -or ($Commit -and $candidate.candidate_commit -cne $Commit)) {
        throw 'Candidate metadata mismatch.'
    }
    Assert-WindowsIdentity $candidate.identity $candidate.version $candidate.candidate_commit
    return $candidate
}

function Assert-WindowsExecutable([string]$Root, $Candidate) {
    $exe = Join-Path $Root 'Unbound.exe'
    $identity = & $exe --version --json | Out-String | ConvertFrom-Json -ErrorAction Stop
    if ($LASTEXITCODE -ne 0) { throw 'Unable to query binary identity.' }
    Assert-WindowsIdentity $identity $Candidate.version $Candidate.candidate_commit
}

# WinDivert may be shared. Observe changes; never stop a service or delete a runtime.
function Get-WindowsRuntimeSnapshot {
    $ErrorActionPreference = 'Stop'
    $root = Join-Path ([Environment]::GetFolderPath('CommonApplicationData')) 'Unbound'
    $directories = @()
    if (Test-Path -LiteralPath $root) {
        $item = Get-Item -LiteralPath $root -Force
        if (-not $item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw 'Unexpected runtime root.'
        }
        $directories = @(Get-ChildItem -LiteralPath $root -Directory -Filter 'runtime-*' -Force | Select-Object -ExpandProperty Name)
    }
    $drivers = @(Get-CimInstance Win32_SystemDriver -Filter "Name LIKE 'WinDivert%'" -OperationTimeoutSec 10 |
        ForEach-Object { "$($_.Name)|$($_.State)|$($_.StartMode)|$($_.PathName)" })
    return [pscustomobject]@{ drivers=$drivers; directories=$directories }
}

function Get-WindowsCleanupStage($Before, [int]$ProcessesLeft) {
    $stage = [pscustomobject]@{
        name='CLEANUP'; status='FAIL'; error=$null; at=(Get-Date).ToString('o')
        processesLeft=$ProcessesLeft; driverChanged=$null; newRuntimes=$null
    }
    if ($null -eq $Before) { $stage.error='RUNTIME_BASELINE_MISSING'; return $stage }
    try { $after = Get-WindowsRuntimeSnapshot } catch {
        $stage.error='RUNTIME_INSPECTION_FAILED'
        return $stage
    }
    $stage.driverChanged = $Before.drivers.Count -ne $after.drivers.Count -or
        @($after.drivers | Where-Object { $_ -notin $Before.drivers }).Count -gt 0
    $stage.newRuntimes = @($after.directories | Where-Object { $_ -notin $Before.directories }).Count
    if ($ProcessesLeft) { $stage.error='PROCESSES_REMAIN' }
    elseif ($stage.driverChanged) { $stage.error='WINDIVERT_STATE_CHANGED' }
    elseif ($stage.newRuntimes) { $stage.error='RUNTIME_REMAINS' }
    else { $stage.status='PASS' }
    return $stage
}

# --test reports TLS handshakes, not Doctor. A complete report can contain failures.
function Get-TlsProbeStage($ExitCode, [bool]$TimedOut, [string]$Stdout) {
    $stage = [pscustomobject]@{
        name='TLS_PROBE_OUTPUT'; status='FAIL'; error=$null; at=(Get-Date).ToString('o')
        reachable=@(); failed=@()
    }
    if ($TimedOut) { $stage.error='PROCESS_TIMEOUT'; return $stage }
    if ($null -eq $ExitCode -or $ExitCode -ne 0) { $stage.error='PROCESS_FAILED'; return $stage }
    $pending = @('YouTube','Discord','Instagram','Cloudflare','Ozon')
    foreach ($line in Get-Content -LiteralPath $Stdout -ErrorAction Stop) {
        if ($line -cnotmatch '^\s*\S+\s+(YouTube|Discord|Instagram|Cloudflare|Ozon)\s+(OK|FAIL)\s+\(.+\)\s*$') { continue }
        $target = $Matches[1]
        if ($target -notin $pending) { $stage.error='DUPLICATE_TLS_TARGET'; return $stage }
        $pending = @($pending | Where-Object { $_ -ne $target })
        if ($Matches[2] -eq 'OK') { $stage.reachable += $target } else { $stage.failed += $target }
    }
    if ($pending.Count) { $stage.error='INCOMPLETE_TLS_REPORT' } else { $stage.status='PASS' }
    return $stage
}

function Test-AutoTuneTerminalResult([pscustomobject]$Capture, [switch]$AllowNoWinner, [string]$ActivationPattern) {
    if ($Capture.timedOut) { return 'PROCESS_TIMEOUT' }
    if (-not (Test-Path -LiteralPath $Capture.stdout -PathType Leaf)) { return 'AUTOTUNE_RESULT_MISSING' }
    $text = [IO.File]::ReadAllText($Capture.stdout)
    $records = [regex]::Matches($text, '(?m)^AUTOTUNE_RESULT_JSON=(.*)$')
    if ($records.Count -ne 1) { return 'AUTOTUNE_RESULT_COUNT_INVALID' }
    try { $result = $records[0].Groups[1].Value | ConvertFrom-Json -ErrorAction Stop } catch { return 'AUTOTUNE_RESULT_MALFORMED' }
    if ($null -eq $result) { return 'AUTOTUNE_RESULT_MALFORMED' }
    if ($Capture.exitCode -ne 0) {
        if ($AllowNoWinner -and $Capture.exitCode -eq 1 -and $result.cancelled -eq $false -and $result.lifecycle_failures -eq 0 -and
            $result.error_category -eq 'AUTOTUNE_INTERNAL_FAILURE' -and $result.error -eq 'no profile improved connectivity without regressions') { return $null }
        return "PROCESS_EXIT_$($Capture.exitCode)"
    }
    foreach ($field in 'completed','cancelled','lifecycle_failures','profiles_total','profiles_attempted','profiles_completed','profiles_failed_to_start','winner','baseline') {
        if ($result.PSObject.Properties.Name -notcontains $field) { return 'AUTOTUNE_RESULT_INCOMPLETE' }
    }
    if ($result.completed -isnot [bool] -or -not $result.completed -or $result.cancelled -isnot [bool] -or $result.cancelled -or
        $result.lifecycle_failures -ne 0 -or $result.profiles_total -le 0 -or $result.profiles_failed_to_start -ne 0) { return 'AUTOTUNE_RESULT_FAILED' }
    if ($result.PSObject.Properties['no_action_needed'] -and $result.no_action_needed -eq $true) {
        $targets = @($result.baseline.PSObject.Properties)
        if ($targets.Count -eq 0 -or $targets.Count -ne $result.baseline_available -or
            @($targets | Where-Object { $_.Value.OK -isnot [bool] -or -not $_.Value.OK }).Count -ne 0 -or
            $result.winner -ne '' -or $result.profiles_attempted -ne 0 -or $result.profiles_completed -ne 0) { return 'AUTOTUNE_RESULT_INCOHERENT' }
        return $null
    }
    if ($result.profiles_attempted -ne $result.profiles_total -or $result.profiles_completed -ne $result.profiles_total -or
        [string]::IsNullOrWhiteSpace($result.winner)) { return 'AUTOTUNE_RESULT_INCOMPLETE' }
    if ($ActivationPattern -and $text -notmatch $ActivationPattern) { return 'LAUNCHER_LIFECYCLE_INCOMPLETE' }
    return $null
}

# Exercise the shipped batch entry points, not a second invocation of the CLI.
# A normal exit lets the CLI clean up its driver and extracted runtime.
function Get-LauncherSmokeSpec([string]$LauncherPath, [string]$Bundle, [int]$AutoTuneSeconds) {
    $name = Split-Path -Leaf $LauncherPath
    $stdin = $null
    $timeout = 45
    $pattern = '(?s)Engine started successfully.*Engine stopped'
    if ($name -eq 'service_control.cmd') {
        $stdin = Join-Path $Bundle 'service_control.stdin.txt'
        [IO.File]::WriteAllText($stdin, "12`r`n", [Text.Encoding]::ASCII)
        $pattern = 'UNBOUND CONTROL CENTER'
    } elseif ($name -eq 'general_autotune.cmd') {
        $timeout = $AutoTuneSeconds
    }
    # cmd expands %variables% even inside double quotes.
    $path = (Resolve-Path -LiteralPath $LauncherPath -ErrorAction Stop).Path
    if ($path.Contains('%')) { throw 'Launcher path must not contain percent signs.' }
    return [pscustomobject]@{
        arguments = [string[]]@('/d','/v:off','/s','/c',"`"`"$path`" --acceptance-smoke`"")
        stdin = $stdin
        timeoutSeconds = $timeout
        pattern = $pattern
    }
}

function Test-LauncherSmokeResult([string]$LauncherPath, $Spec, $Capture, [switch]$AllowNoWinner) {
    if ($Capture.timedOut) { return 'PROCESS_TIMEOUT' }
    if ($null -eq $Capture.exitCode) { return 'PROCESS_EXIT_MISSING' }
    if (-not (Test-Path -LiteralPath $Capture.stdout -PathType Leaf)) { return 'LAUNCHER_OUTPUT_MISSING' }
    if ((Split-Path -Leaf $LauncherPath) -eq 'general_autotune.cmd') {
        return Test-AutoTuneTerminalResult $Capture -AllowNoWinner:$AllowNoWinner -ActivationPattern $Spec.pattern
    }
    if ($Capture.exitCode -ne 0) { return "PROCESS_EXIT_$($Capture.exitCode)" }
    if ([IO.File]::ReadAllText($Capture.stdout) -notmatch $Spec.pattern) { return 'LAUNCHER_LIFECYCLE_INCOMPLETE' }
    return $null
}

function Expand-VerifiedWindowsBundle([string]$Archive, [string]$Destination, [string]$ExpectedSHA256) {
    $ErrorActionPreference = 'Stop'
    Add-Type -AssemblyName System.IO.Compression, System.IO.Compression.FileSystem
    $stream = [IO.File]::OpenRead($Archive)
    try {
        if ((Get-FileHash -InputStream $stream -Algorithm SHA256).Hash -ne $ExpectedSHA256) { throw 'Archive SHA-256 mismatch.' }
        $stream.Position = 0
        $zip = [IO.Compression.ZipArchive]::new($stream, [IO.Compression.ZipArchiveMode]::Read)
        try {
            $remaining = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
            foreach ($name in (Get-WindowsBundleSources).Keys) { [void]$remaining.Add($name) }
            [void]$remaining.Add('BUNDLE_SHA256SUMS.txt')
            foreach ($entry in $zip.Entries) {
                if (-not $remaining.Remove($entry.FullName)) { throw "Unexpected or duplicate ZIP entry: $($entry.FullName)" }
            }
            if ($remaining.Count) { throw 'Incomplete public ZIP.' }
            New-Item -ItemType Directory -Path $Destination | Out-Null
            foreach ($entry in $zip.Entries) {
                [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, (Join-Path $Destination $entry.FullName))
            }
        } finally { $zip.Dispose() }
    } finally { $stream.Dispose() }
}
