# Builds a Linux package for the Ultra slot in bin\household.
# It reads no configuration or secrets.
param([ValidateSet('amd64', 'arm64')][string]$Arch = 'amd64')
$ErrorActionPreference = 'Stop'
$root = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).Path
$out = Join-Path $root 'bin\household'
if (Test-Path $out) { Remove-Item -Recurse -Force $out }
New-Item -ItemType Directory -Force $out | Out-Null

$saved = @{ CGO_ENABLED = $env:CGO_ENABLED; GOOS = $env:GOOS; GOARCH = $env:GOARCH }
$env:CGO_ENABLED = '0'; $env:GOOS = 'linux'; $env:GOARCH = $Arch
try {
    go build -C $root -trimpath -o (Join-Path $out 'marmalade') ./cmd/marmalade
    if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
} finally {
    foreach ($name in $saved.Keys) { Set-Item "Env:$name" $saved[$name] }
}

$files = 'deploy\ultra\install.sh', 'deploy\ultra\verify.sh', 'deploy\ultra\nginx-marmalade.conf',
    'deploy\ultra\server.env.example', 'deploy\systemd\marmalade-household.service',
    'deploy\systemd\marmalade-backup.service', 'deploy\systemd\marmalade-backup.timer'
foreach ($file in $files) {
    $text = [IO.File]::ReadAllText((Join-Path $root $file)) -replace "`r`n", "`n"
    [IO.File]::WriteAllText((Join-Path $out (Split-Path $file -Leaf)), $text)
}

$revision = git -C $root rev-parse --short HEAD
if (git -C $root status --porcelain) { $revision += '-dirty' }
[IO.File]::WriteAllText((Join-Path $out 'VERSION'), "$(Get-Date -Format yyyyMMdd-HHmmss)-$revision`n")

$sums = Get-ChildItem $out -File | Sort-Object Name | ForEach-Object {
    "$((Get-FileHash -Algorithm SHA256 $_.FullName).Hash.ToLower())  $($_.Name)"
}
[IO.File]::WriteAllText((Join-Path $out 'SHA256SUMS'), ($sums -join "`n") + "`n")
Write-Host "Package ready: $out"
