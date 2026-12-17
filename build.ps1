$ErrorActionPreference = "Stop"
# Builds the Nowt binaries: nowt.exe (Windows) and nowt-linux-amd64 (Linux).
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $root

$env:CGO_ENABLED = "0"
go build -o nowt.exe ./cmd/nowt
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$env:GOOS = "linux"
$env:GOARCH = "amd64"
go build -o nowt-linux-amd64 ./cmd/nowt
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "Built nowt.exe and nowt-linux-amd64"
