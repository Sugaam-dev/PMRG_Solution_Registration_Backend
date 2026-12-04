param(
    [Parameter(Position = 0)]
    [ValidateSet('up', 'down', 'version', 'force')]
    [string]$Command = 'up',

    [Parameter(Position = 1)]
    [string]$Arg = ''
)

$ErrorActionPreference = 'Stop'
$backendDir = Split-Path -Parent $PSScriptRoot
$migrationsDir = Join-Path $backendDir 'migrations'

$dsn = $env:MIGRATION_DATABASE_URL
if (-not $dsn) {
    $dsn = 'postgres://pmrg_migrator:pmrg_local_migrator_pw@postgres:5432/pmrg_dev?sslmode=disable&search_path=pmrg'
}

# Safeguard: refuse non-local migration targets unless explicitly overridden.
$uri = [System.Uri]$dsn
if ($uri.Host -notin @('127.0.0.1', 'localhost', '::1', 'postgres')) {
    throw "Refusing migration against non-local host '$($uri.Host)'."
}

$migrateArgs = @('-path=/migrations', "-database=$dsn", $Command)
if ($Arg -ne '') {
    $migrateArgs += $Arg
}

docker run --rm --network backend_default -v "${migrationsDir}:/migrations" migrate/migrate:v4.19.1 @migrateArgs
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
