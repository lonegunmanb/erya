<#
.SYNOPSIS
    Cleans up merged local branches and obsolete remote branches (including sofa/* run branches).

.DESCRIPTION
    Defaults to dry-run mode (prints what would be deleted without modifying git refs).
    Pass -Apply to perform the actual deletions. Protected branches (main, master, HEAD,
    and the currently checked-out branch) are never deleted.

.EXAMPLE
    .\scripts\cleanup-branches.ps1
    .\scripts\cleanup-branches.ps1 -IncludeSofaUnmerged -Apply
#>
[CmdletBinding()]
param(
    [string]$Remote = "origin",
    [string]$BaseBranch = "main",
    [switch]$IncludeSofaUnmerged,
    [switch]$Apply
)

$ErrorActionPreference = "Stop"

function Invoke-Git {
    param([string[]]$GitArgs)
    $prev = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    try {
        $out = & git @GitArgs 2>&1
        $code = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $prev
    }
    if ($code -ne 0) {
        throw "git $($GitArgs -join ' ') failed (exit $code): $($out -join [Environment]::NewLine)"
    }
    return $out
}

Write-Host "Fetching and pruning $Remote..."
Invoke-Git @("fetch", $Remote, "--prune") | Out-Null

$currentBranch = (Invoke-Git @("branch", "--show-current") | Select-Object -First 1).Trim()
$protected = @("main", "master", "HEAD", $BaseBranch)
if ($currentBranch) {
    $protected += $currentBranch
}

# 1. Local branches merged into BaseBranch
$localTargets = @(
    Invoke-Git @("branch", "--merged", $BaseBranch) |
        ForEach-Object { ($_ -replace '^\*?\s+', '').Trim() } |
        Where-Object { $_ -and ($protected -notcontains $_) }
)

# 2. Remote branches merged into Remote/BaseBranch
$remotePrefix = "$Remote/"
$remoteRef = "$Remote/$BaseBranch"
$remoteMerged = @(
    Invoke-Git @("branch", "-r", "--merged", $remoteRef) |
        ForEach-Object { $_.Trim() } |
        Where-Object {
            $_ -and
            $_ -notmatch '\s->\s' -and
            $_.StartsWith($remotePrefix)
        } |
        ForEach-Object { $_.Substring($remotePrefix.Length) } |
        Where-Object { $protected -notcontains $_ }
)

# 3. Optional: unmerged (e.g. squash-merged / superseded) sofa/* remote branches
$remoteSofaUnmerged = @()
if ($IncludeSofaUnmerged) {
    $remoteSofaUnmerged = @(
        Invoke-Git @("branch", "-r", "--no-merged", $remoteRef) |
            ForEach-Object { $_.Trim() } |
            Where-Object {
                $_ -and
                $_ -notmatch '\s->\s' -and
                $_.StartsWith("$remotePrefix`sofa/")
            } |
            ForEach-Object { $_.Substring($remotePrefix.Length) } |
            Where-Object { $protected -notcontains $_ }
    )
}

$remoteTargets = @($remoteMerged + $remoteSofaUnmerged | Sort-Object -Unique)

Write-Host ""
Write-Host "=== Cleanup Plan (Apply=$($Apply.IsPresent)) ==="
Write-Host "Local branches to delete ($($localTargets.Count)):"
if ($localTargets.Count -eq 0) {
    Write-Host "  (none)"
} else {
    $localTargets | ForEach-Object { Write-Host "  $_" }
}

Write-Host "Remote ($Remote) branches to delete ($($remoteTargets.Count)):"
if ($remoteTargets.Count -eq 0) {
    Write-Host "  (none)"
} else {
    $remoteTargets | ForEach-Object { Write-Host "  $_" }
}

if (-not $Apply) {
    Write-Host ""
    Write-Host "Dry-run complete. Re-run with -Apply to execute deletions."
    exit 0
}

foreach ($branch in $localTargets) {
    Write-Host "Deleting local branch: $branch"
    Invoke-Git @("branch", "-d", $branch) | Out-Null
}

if ($remoteTargets.Count -gt 0) {
    # Batch remote deletions (chunks of 20 to stay well under command-line limits)
    $chunkSize = 20
    for ($i = 0; $i -lt $remoteTargets.Count; $i += $chunkSize) {
        $end = [Math]::Min($i + $chunkSize - 1, $remoteTargets.Count - 1)
        $chunk = @($remoteTargets[$i..$end])
        Write-Host "Deleting $($chunk.Count) remote branch(es) from $Remote..."
        Invoke-Git (@("push", $Remote, "--delete") + $chunk) | Out-Null
    }
}

Write-Host "Final prune..."
Invoke-Git @("fetch", $Remote, "--prune") | Out-Null
Write-Host "Done."
