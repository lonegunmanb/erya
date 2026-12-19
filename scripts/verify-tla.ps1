#!/usr/bin/env pwsh
param(
    [switch]$Force = $false
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$PinnedSha256 = 'd532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5'
$RepoRoot = Split-Path -Parent $PSScriptRoot
$JarPath = Join-Path $RepoRoot 'tools/tla/tla2tools.jar'
$FetchScript = Join-Path $RepoRoot 'scripts/fetch-tla2tools.ps1'
$OutDir = Join-Path $RepoRoot 'verification/tla/generated'
$LockFile = Join-Path $OutDir 'proofs.lock.json'

function Invoke-Checked {
    param(
        [Parameter(Mandatory = $true)][string]$Exe,
        [Parameter(Mandatory = $true)][string[]]$Arguments
    )
    & $Exe @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "$Exe $($Arguments -join ' ') exited with code $LASTEXITCODE"
    }
}

if (-not (Test-Path -LiteralPath $JarPath)) {
    & $FetchScript
} else {
    $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $JarPath).Hash.ToLowerInvariant()
    if ($hash -ne $PinnedSha256) {
        & $FetchScript
    }
}
if (-not (Test-Path -LiteralPath $JarPath)) {
    throw "tla2tools.jar missing at $JarPath"
}

$specs = @()
$referenceDir = Join-Path $RepoRoot 'tools/specgen/testdata'
if (Test-Path -LiteralPath $referenceDir) {
    $specs += @(Get-ChildItem -LiteralPath $referenceDir -Filter '*_spec.go' -File | Sort-Object FullName)
}
$contractsDir = Join-Path $RepoRoot 'contracts/actors'
if (Test-Path -LiteralPath $contractsDir) {
    $specs += @(Get-ChildItem -LiteralPath $contractsDir -Filter '*_spec.go' -File | Sort-Object FullName)
}
if ($specs.Count -eq 0) {
    throw 'no actor spec files found to verify'
}

New-Item -ItemType Directory -Force -Path $OutDir | Out-Null

$tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("erya-specgen-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null
try {
    $bin = Join-Path $tmpDir 'specgen'
    Push-Location $RepoRoot
    try {
        Invoke-Checked -Exe 'go' -Arguments @('build', '-o', $bin, './tools/specgen/cmd/specgen')
    } finally {
        Pop-Location
    }

    $verifyArgs = @('--verify', '--lock-file', $LockFile, '--jar', $JarPath)
    if ($Force) {
        $verifyArgs += '--force'
    }
    foreach ($spec in $specs) {
        $specPath = $spec.FullName
        Write-Host "specgen: generating TLA+ for $specPath"
        Invoke-Checked -Exe $bin -Arguments @('--spec', $specPath, '--tla-out', $OutDir)
        Invoke-Checked -Exe $bin -Arguments @('--spec', $specPath, '--tla-out', $OutDir, '--check')
        Invoke-Checked -Exe $bin -Arguments (@('--spec', $specPath, '--tla-out', $OutDir) + $verifyArgs)
    }
} finally {
    Remove-Item -LiteralPath $tmpDir -Recurse -Force -ErrorAction SilentlyContinue
}
