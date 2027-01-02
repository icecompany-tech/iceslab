[CmdletBinding()]
param(
    [int]$TimeoutSeconds = 180
)

$ErrorActionPreference = 'Stop'
$required = @(
    'TestNativeP1ProfileContract',
    'TestNativeBindingWrites',
    'TestNativeBindingUpdateRollsBackWhenRiverInsertFails',
    'TestNativeBindingCreateRollsBackWhenRiverInsertFails',
    'TestNativeSubscriptionPreviewScopes'
)

$pattern = '^(TestNativeP1ProfileContract|TestNativeBindingWrites|TestNativeBindingUpdateRollsBackWhenRiverInsertFails|TestNativeBindingCreateRollsBackWhenRiverInsertFails|TestNativeSubscriptionPreviewScopes)$'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).Path
$panelDir = Join-Path $repoRoot 'apps\panel'
Push-Location $panelDir
try {
    $json = & go test -json -count=1 -timeout "${TimeoutSeconds}s" ./parity -run $pattern 2>&1
    $goExit = $LASTEXITCODE
} finally {
    Pop-Location
}

$events = @()
foreach ($line in $json) {
    try {
        $event = $line | ConvertFrom-Json
        if ($event.Test) {
            $events += $event
        }
    } catch {
        # Keep compiler and harness diagnostics visible below; only JSON test
        # events participate in the exact required-test assertion.
    }
}

$terminal = @($events | Where-Object { $_.Action -in @('pass', 'skip', 'fail') })
$missing = @($required | Where-Object {
    $name = $_
    -not (@($terminal | Where-Object { $_.Test -eq $name }).Count -gt 0)
})
$bad = @($required | Where-Object {
    $name = $_
    $root = @($terminal | Where-Object { $_.Test -eq $name })
    $descendants = @($terminal | Where-Object { $_.Test -like "$name/*" })
    ($root.Count -ne 1 -or $root[0].Action -ne 'pass' -or
        @($descendants | Where-Object { $_.Action -in @('skip', 'fail') }).Count -ne 0)
})
$passed = @($required | Where-Object {
    $name = $_
    $root = @($terminal | Where-Object { $_.Test -eq $name })
    $descendants = @($terminal | Where-Object { $_.Test -like "$name/*" })
    ($root.Count -eq 1 -and $root[0].Action -eq 'pass' -and
        @($descendants | Where-Object { $_.Action -in @('skip', 'fail') }).Count -eq 0)
})

$json | ForEach-Object { $_ }
if ($goExit -ne 0 -or $missing.Count -ne 0 -or $bad.Count -ne 0 -or $passed.Count -ne $required.Count) {
    if ($missing.Count -ne 0) { Write-Error "Missing required native tests: $($missing -join ', ')" }
    if ($bad.Count -ne 0) { Write-Error "Required native tests were not PASS: $($bad -join ', ')" }
    if ($goExit -ne 0) { Write-Error "go test exited with code $goExit" }
    exit 1
}

Write-Output "PASS: $($required -join ', ')"
