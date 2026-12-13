#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$Version
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$ProjectRoot = Split-Path (Split-Path $PSScriptRoot -Parent) -Parent
. (Join-Path $PSScriptRoot 'windows_bundle.ps1')

$MetadataVersion = (Get-Content -LiteralPath (Join-Path $ProjectRoot 'wails.json') -Raw | ConvertFrom-Json).info.productVersion
if ([string]::IsNullOrWhiteSpace($Version)) {
    $Version = $MetadataVersion
} elseif ($Version -cne $MetadataVersion) {
    throw "Requested version $Version does not match canonical wails.json version $MetadataVersion"
}
$binary = Join-Path $ProjectRoot 'build\bin\unbound.exe'
if (-not (Test-Path -LiteralPath $binary -PathType Leaf)) {
    throw "Windows binary not found: $binary"
}
$candidateCommit = (& git -C $ProjectRoot rev-parse --verify HEAD).Trim()
if ($LASTEXITCODE -ne 0) { throw 'Cannot determine release commit.' }
$binaryHash = (Get-FileHash -LiteralPath $binary -Algorithm SHA256).Hash.ToLowerInvariant()
$identity = (& $binary --version --json | Out-String | ConvertFrom-Json)
if ($LASTEXITCODE -ne 0) { throw 'Cannot read Windows release binary identity.' }
New-WindowsBundlePair -ProjectRoot $ProjectRoot -Version $Version -CandidateCommit $candidateCommit -BinaryHash $binaryHash -Identity $identity
