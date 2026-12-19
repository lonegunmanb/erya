#!/usr/bin/env pwsh
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$PinnedSha256 = 'd532ba31aafe17afba1130f92410d9257454ff7393d1eb2fe032f0c07f352da5'
$DownloadUrl = 'https://github.com/tlaplus/tlaplus/releases/download/v1.7.1/tla2tools.jar'
$RepoRoot = Split-Path -Parent $PSScriptRoot
$TargetDir = Join-Path $RepoRoot 'tools/tla'
$TargetPath = Join-Path $TargetDir 'tla2tools.jar'
$TempPath = Join-Path $TargetDir 'tla2tools.jar.tmp'

if (Test-Path -LiteralPath $TargetPath) {
    $existingHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $TargetPath).Hash.ToLowerInvariant()
    if ($existingHash -eq $PinnedSha256) {
        Write-Host 'tla2tools.jar already verified (SHA-256 OK)'
        exit 0
    }
    # Never retain a corrupted or tampered jar on disk.
    Remove-Item -LiteralPath $TargetPath -Force
}

New-Item -ItemType Directory -Force -Path $TargetDir | Out-Null

try {
    Invoke-WebRequest -Uri $DownloadUrl -OutFile $TempPath -UseBasicParsing
    $downloadedHash = (Get-FileHash -Algorithm SHA256 -LiteralPath $TempPath).Hash.ToLowerInvariant()
    if ($downloadedHash -ne $PinnedSha256) {
        Remove-Item -LiteralPath $TempPath -Force -ErrorAction SilentlyContinue
        throw "tla2tools.jar SHA-256 mismatch: expected $PinnedSha256, got $downloadedHash"
    }
    Move-Item -LiteralPath $TempPath -Destination $TargetPath -Force
    Write-Host 'tla2tools.jar downloaded and verified (SHA-256 OK)'
} catch {
    if (Test-Path -LiteralPath $TempPath) {
        Remove-Item -LiteralPath $TempPath -Force -ErrorAction SilentlyContinue
    }
    throw
}
