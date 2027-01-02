$ErrorActionPreference = 'Stop'
$pg = 'C:\Program Files\PostgreSQL\18\bin'
$root = Join-Path ([IO.Path]::GetTempPath()) ('iceslab-migration-rehearsal-' + [guid]::NewGuid().ToString('N'))
$data = Join-Path $root 'data'
$pass = Join-Path $root 'pass'
$log = Join-Path $root 'pg.log'
$testLog = Join-Path $root 'go-test.log'
$started = $false
$keep = $env:PANEL_MIGRATION_REHEARSAL_KEEP -eq '1'
$repo = 'C:\dev\03-icecompany\iceslab-blackhole\apps\panel'
try {
  Push-Location $repo
  New-Item -ItemType Directory -Path $root | Out-Null
  Set-Content -LiteralPath $pass -Value 'fixture-pass' -NoNewline
  & (Join-Path $pg 'initdb.exe') '-D' $data '-U' 'fixture' '--pwfile' $pass '--auth-host=scram-sha-256' '--auth-local=scram-sha-256' | Out-Null
  $port = Get-Random -Minimum 57001 -Maximum 57990
  $startArgs = "-D `"$data`" -o `"-p $port`" -l `"$log`" -w start"
  Start-Process -FilePath (Join-Path $pg 'pg_ctl.exe') -ArgumentList $startArgs -WindowStyle Hidden -Wait | Out-Null
  $started = $true
  $ready = $false
  for ($i = 0; $i -lt 80; $i++) {
    & (Join-Path $pg 'pg_isready.exe') '-h' '127.0.0.1' '-p' "$port" | Out-Null
    if ($LASTEXITCODE -eq 0) { $ready = $true; break }
    Start-Sleep -Milliseconds 250
  }
  if (-not $ready) { throw 'postgres did not become ready' }
  $env:PGPASSFILE = $pass
  $env:PGPASSWORD = Get-Content -LiteralPath $pass -Raw
  & (Join-Path $pg 'createdb.exe') '--host=127.0.0.1' "--port=$port" '--username=fixture' 'iceslab_migration_rehearsal_test' | Out-Null
  $env:PANEL_MIGRATION_REHEARSAL_DATABASE_URL = "postgres://fixture@127.0.0.1:$port/iceslab_migration_rehearsal_test"
  $env:PANEL_MIGRATION_REHEARSAL_PG_BIN = Join-Path $pg 'pg_dump.exe'
  $env:PANEL_MIGRATION_REHEARSAL_PG_RESTORE = Join-Path $pg 'pg_restore.exe'
  $env:GOMAXPROCS = '2'
  Set-Content -LiteralPath (Join-Path $root 'stage') -Value 'before-go-test'
  Write-Host "Running Go migration rehearsal on loopback port $port"
  & go test ./internal/platform/schema -run '^TestGoMigrationRehearsal$' -count=1 -timeout=4m -v 2>&1 | Tee-Object -FilePath $testLog
  $goExit = $LASTEXITCODE
  if ($env:PANEL_MIGRATION_REHEARSAL_RESULT) { Copy-Item -LiteralPath $testLog -Destination $env:PANEL_MIGRATION_REHEARSAL_RESULT -Force }
  if ($goExit -ne 0) { exit $goExit }
} finally {
  if ($started) {
    Start-Process -FilePath (Join-Path $pg 'pg_ctl.exe') -ArgumentList @('-D', $data, '-m', 'fast', 'stop') -WindowStyle Hidden | Out-Null
    Start-Sleep -Seconds 1
  }
  if (-not $keep) { Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue }
  else { Write-Host "Keeping temporary rehearsal directory: $root" }
  Pop-Location
}
