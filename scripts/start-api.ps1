param(
    [int]$Port = 0
)

$ErrorActionPreference = 'Stop'
$backendDir = Split-Path -Parent $PSScriptRoot
$envFile = Join-Path $backendDir '.env'

if (-not (Test-Path $envFile)) {
    throw "Missing $envFile. Copy .env.example to .env first."
}

foreach ($line in Get-Content -LiteralPath $envFile) {
    if ($line -notmatch '^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=(.*)$') { continue }
    $name = $Matches[1]
    $value = $Matches[2].Trim()
    if ($value.Length -ge 2 -and (($value.StartsWith('"') -and $value.EndsWith('"')) -or
        ($value.StartsWith("'") -and $value.EndsWith("'")))) {
        $value = $value.Substring(1, $value.Length - 2)
    }
    [Environment]::SetEnvironmentVariable($name, $value, 'Process')
}

if ($Port -gt 0) {
    $env:HTTP_PORT = "$Port"
} elseif (-not $env:HTTP_PORT -or (Get-NetTCPConnection -LocalPort ([int]$env:HTTP_PORT) -State Listen -ErrorAction SilentlyContinue)) {
    Write-Host "Port $($env:HTTP_PORT) is already in use; starting backend on port 8081."
    $env:HTTP_PORT = '8081'
}

if ($env:CORS_ALLOWED_ORIGINS -and $env:CORS_ALLOWED_ORIGINS -notmatch '127\.0\.0\.1:3000') {
    $env:CORS_ALLOWED_ORIGINS = "$($env:CORS_ALLOWED_ORIGINS),http://127.0.0.1:3000"
}

Push-Location $backendDir
try {
    go run ./cmd/api
} finally {
    Pop-Location
}
