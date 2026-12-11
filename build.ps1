# Builds bin/SquadVoice.exe (pure Go, no C compiler needed).
# Usage: ./build.ps1 [-Version 1.2.3]
param(
    [string]$Version = 'dev'
)
$ErrorActionPreference = 'Stop'
if ($Version -notmatch '^[0-9A-Za-z.+-]+$') {
    Write-Error "Invalid -Version '$Version': use only letters, digits, '.', '+' and '-'."
    exit 2
}
Set-Location -Path $PSScriptRoot
$env:CGO_ENABLED = '0'
$env:GOOS = 'windows'
New-Item -ItemType Directory -Force -Path bin | Out-Null
go build -trimpath -ldflags "-H windowsgui -s -w -X main.version=$Version" -o bin/SquadVoice.exe ./cmd/squadvoice
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
Write-Host "Built bin/SquadVoice.exe ($Version)"
