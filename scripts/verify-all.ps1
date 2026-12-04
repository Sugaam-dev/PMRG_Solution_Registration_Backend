$ErrorActionPreference = 'Stop'
$backendDir = Split-Path -Parent $PSScriptRoot
Push-Location $backendDir
try {
    Write-Host "==> 1. Checking formatting (gofmt)"
    $unformatted = gofmt -l .
    if ($unformatted) {
        throw "Unformatted Go files:`n$unformatted"
    }

    Write-Host "==> 2. Verifying modules (go mod verify)"
    go mod verify
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> 3. Running go vet"
    go vet ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> 4. Running unit tests"
    go test -count=1 ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> 5. Running real PostgreSQL integration tests (Testcontainers)"
    go test -v -tags=integration -count=1 ./tests/integration/...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> 6. Running Linux Docker race detector tests (unit + isolated integration)"
    $racePgName = "pmrg-race-pg"
    if (docker ps -aq -f "name=^/${racePgName}$") {
        docker rm -f $racePgName | Out-Null
    }
    docker run -d --rm --name $racePgName --network backend_default `
        -e POSTGRES_DB=pmrg_race_init `
        -e POSTGRES_USER=postgres `
        -e POSTGRES_PASSWORD=postgres_race_pw `
        postgres:16-alpine | Out-Null
    try {
        for ($i = 0; $i -lt 30; $i++) {
            docker exec $racePgName pg_isready -U postgres -d pmrg_race_init 2>$null | Out-Null
            if ($LASTEXITCODE -eq 0) { break }
            Start-Sleep -Seconds 1
        }
        docker run --rm --network backend_default `
            -e "PMRG_INTEGRATION_POSTGRES_ADMIN_DSN=postgres://postgres:postgres_race_pw@${racePgName}:5432/pmrg_race_init?sslmode=disable" `
            -v "${backendDir}:/src" `
            -v "pmrg_go_mod_cache:/go/pkg/mod" `
            -w /src `
            golang:1.26.11-bookworm `
            sh -c "go test -race -count=1 ./... && go test -race -v -tags=integration -count=1 ./tests/integration/..."
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    } finally {
        if (docker ps -aq -f "name=^/${racePgName}$") {
            docker rm -f $racePgName | Out-Null
        }
    }

    Write-Host "==> 7. Building all packages"
    go build ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> 8. Verifying sqlc generation consistency"
    sqlc generate
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> 9. Validating OpenAPI 3.1 contract"
    docker run --rm -v "${backendDir}/api:/spec" redocly/cli lint /spec/openapi.yaml
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> 10. Running govulncheck"
    govulncheck ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "Full backend acceptance verification PASSED."
} finally {
    Pop-Location
}
