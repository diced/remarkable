[CmdletBinding()]
param(
    [ValidateSet('x64', 'arm64')]
    [string] $Architecture = [Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
)

$ErrorActionPreference = 'Stop'
$triple = switch ($Architecture) {
    'x64'   { 'x86_64-pc-windows-msvc' }
    'arm64' { 'aarch64-pc-windows-msvc' }
    default { throw 'Choose x64 or arm64.' }
}

Push-Location (Join-Path $PSScriptRoot '..')
$previousTarget = $env:CARGO_TARGET_DIR
try {
    $env:CARGO_TARGET_DIR = Join-Path $PWD 'target'
    $destination = Join-Path $PWD "build/win-$Architecture"

    rustup target add $triple
    if ($LASTEXITCODE -ne 0) { throw "Could not install $triple." }

    cargo build --locked --release --target $triple --bin rmcsv-native
    if ($LASTEXITCODE -ne 0) { throw 'The rmcsv build failed.' }

    New-Item -ItemType Directory -Force -Path $destination | Out-Null
    Copy-Item "$env:CARGO_TARGET_DIR/$triple/release/rmcsv-native.exe" "$destination/rmcsv.exe" -Force
    Write-Output "Built $destination/rmcsv.exe"
} finally {
    $env:CARGO_TARGET_DIR = $previousTarget
    Pop-Location
}
