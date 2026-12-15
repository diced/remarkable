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
    $helper = Join-Path $env:CARGO_TARGET_DIR "clipboard/win-$Architecture"

    rustup target add $triple
    if ($LASTEXITCODE -ne 0) { throw "Could not install $triple." }

    cargo build --locked --release --target $triple --bin rmcsv-native
    if ($LASTEXITCODE -ne 0) { throw 'The rmcsv build failed.' }

    dotnet publish windows/rmcsv-clipboard.csproj -c Release -r "win-$Architecture" `
        -p:SelfContained=false -p:PublishSingleFile=true -p:DebugType=None -o $helper
    if ($LASTEXITCODE -ne 0) { throw 'The clipboard helper build failed.' }

    New-Item -ItemType Directory -Force -Path $destination | Out-Null
    Copy-Item "$env:CARGO_TARGET_DIR/$triple/release/rmcsv-native.exe" "$destination/rmcsv.exe" -Force
    Copy-Item "$helper/rmcsv-clipboard.exe" "$destination/rmcsv-clipboard.exe" -Force
    Write-Output "Built $destination"
} finally {
    $env:CARGO_TARGET_DIR = $previousTarget
    Pop-Location
}
