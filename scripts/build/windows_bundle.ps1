#Requires -Version 5.1
# Archive I/O only. The release entry point obtains the identity from the built executable.
Add-Type -AssemblyName System.IO.Compression, System.IO.Compression.FileSystem
. (Join-Path $PSScriptRoot '..\windows\windows_bundle_check.ps1')

function Write-WindowsBundle {
    param([string]$Path, [hashtable]$Sources, [hashtable]$Hashes)

    $manifestName = 'BUNDLE_SHA256SUMS.txt'
    $manifestPath = Join-Path (Split-Path -Parent $Path) $manifestName
    $names = @($Sources.Keys | Sort-Object)
    $names | ForEach-Object { "$($Hashes[$_])  $_" } | Set-Content -LiteralPath $manifestPath -Encoding ascii
    $Hashes[$manifestName] = (Get-FileHash -LiteralPath $manifestPath -Algorithm SHA256).Hash.ToLowerInvariant()

    $zip = [IO.Compression.ZipFile]::Open($Path, [IO.Compression.ZipArchiveMode]::Create)
    try {
        foreach ($name in $names) {
            [void][IO.Compression.ZipFileExtensions]::CreateEntryFromFile($zip, $Sources[$name], $name)
        }
        [void][IO.Compression.ZipFileExtensions]::CreateEntryFromFile($zip, $manifestPath, $manifestName)
    } finally {
        $zip.Dispose()
    }

    # Verify the finished ZIP, not the staging files. Exact count and names also reject duplicates.
    $zip = [IO.Compression.ZipFile]::OpenRead($Path)
    try {
        if ($zip.Entries.Count -ne $Hashes.Count) { throw "Unexpected entry count in $Path" }
        foreach ($name in $Hashes.Keys) {
            $entry = $zip.GetEntry($name)
            if ($null -eq $entry) { throw "Missing $name in $Path" }
            $stream = $entry.Open()
            try {
                $actual = (Get-FileHash -InputStream $stream -Algorithm SHA256).Hash
                if ($actual -ne $Hashes[$name]) { throw "SHA-256 mismatch for $name in $Path" }
            } finally {
                $stream.Dispose()
            }
        }
    } finally {
        $zip.Dispose()
    }
}

function New-WindowsBundlePair {
    param(
        [Parameter(Mandatory)] [string]$ProjectRoot,
        [Parameter(Mandatory)] [string]$Version,
        [Parameter(Mandatory)] [string]$CandidateCommit,
        [Parameter(Mandatory)] [string]$BinaryHash,
        [Parameter(Mandatory)] $Identity
    )

    Set-StrictMode -Version Latest
    $ErrorActionPreference = 'Stop'
    Assert-WindowsIdentity $Identity $Version $CandidateCommit

    $release = Join-Path $ProjectRoot 'release'
    $base = "unbound-v$Version-windows-amd64"
    $stage = Join-Path $release ".windows-$([Guid]::NewGuid().ToString('N'))"
    New-Item -ItemType Directory -Path $stage -Force | Out-Null
    try {
        $candidate = Join-Path $stage 'CANDIDATE.json'
        [ordered]@{
            candidate_commit = $CandidateCommit
            version = $Version
            exe_sha256 = $BinaryHash
            identity = $Identity
        } | ConvertTo-Json -Depth 4 | Set-Content -LiteralPath $candidate -Encoding utf8

        $sources = @{ 'CANDIDATE.json' = $candidate }
        $hashes = @{ 'Unbound.exe' = $BinaryHash }
        foreach ($suffix in '', '-qa') {
            $files = Get-WindowsBundleSources -QA:($suffix -eq '-qa')
            foreach ($name in $files.Keys) {
                if (-not $sources.ContainsKey($name)) { $sources[$name] = Join-Path $ProjectRoot $files[$name] }
                if (-not $hashes.ContainsKey($name)) {
                    $hashes[$name] = (Get-FileHash -LiteralPath $sources[$name] -Algorithm SHA256).Hash.ToLowerInvariant()
                }
            }
            Write-WindowsBundle -Path (Join-Path $stage "$base$suffix.zip") -Sources $sources -Hashes $hashes
        }

        # Replace only the named pair, making the publishable ZIP visible last.
        $public = Join-Path $release "$base.zip"
        $qa = Join-Path $release "$base-qa.zip"
        $previousQA = "$stage-previous-qa.zip"
        $newQA = Join-Path $stage "$base-qa.zip"
        $newPublic = Join-Path $stage "$base.zip"
        $hadQA = [IO.File]::Exists($qa)
        if ($hadQA) { [IO.File]::Replace($newQA, $qa, $previousQA) }
        else { [IO.File]::Move($newQA, $qa) }
        try {
            if ([IO.File]::Exists($public)) { [IO.File]::Replace($newPublic, $public, (Join-Path $stage 'previous.zip')) }
            else { [IO.File]::Move($newPublic, $public) }
        } catch {
            if ($hadQA) { [IO.File]::Replace($previousQA, $qa, (Join-Path $stage 'rejected.zip')) }
            else { [IO.File]::Delete($qa) }
            throw
        }
        if ($hadQA) { [IO.File]::Delete($previousQA) }
        Write-Output $public
        Write-Output $qa
    } finally {
        Remove-Item -LiteralPath $stage -Recurse -Force
    }
}
