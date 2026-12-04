$ErrorActionPreference = 'Stop'
$backendDir = Split-Path -Parent $PSScriptRoot
Push-Location $backendDir
try {
    Write-Host "==> Checking formatting (gofmt)"
    $unformatted = gofmt -l .
    if ($unformatted) {
        throw "Unformatted Go files:`n$unformatted"
    }

    Write-Host "==> Verifying modules (go mod verify)"
    go mod verify
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> Running go vet"
    go vet ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> Running unit tests"
    go test -count=1 ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> Building packages"
    go build ./...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "Fast backend verification PASSED."
} finally {
    Pop-Location
}
