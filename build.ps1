$ErrorActionPreference = "Stop"
# Builds the Nowt binaries: nowt.exe (Windows) and nowt-linux-amd64 (Linux).
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $root

$tag = ""
try {
    $tag = (git describe --tags --abbrev=0 2>$null | Out-String).Trim()
} catch {
    $tag = ""
}
$ver = "dev"
if ($tag) {
    $ver = $tag.TrimStart("v", "V")
}
$winLdflags = "-X nowt/internal/runtime.Version=$ver"
$linuxLdflags = "-s -w -X nowt/internal/runtime.Version=$ver"

$env:CGO_ENABLED = "0"
go build -ldflags $winLdflags -o nowt.exe ./cmd/nowt
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$env:GOOS = "linux"
$env:GOARCH = "amd64"
go build -ldflags $linuxLdflags -o nowt-linux-amd64 ./cmd/nowt
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "Built nowt.exe and nowt-linux-amd64 ($ver)"
