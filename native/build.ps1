$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath $PSScriptRoot
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"
$env:GOOS="wasip1"
$env:GOARCH="wasm"
go build -trimpath -ldflags="-s -w" -o examples/sum.wasm ./examples/sum
if ($LASTEXITCODE) {throw 'WASI build failed'}
$env:GOARCH="amd64"
$env:GOOS = "windows"
go test ./...
if ($LASTEXITCODE) {throw 'go test failed'}
go build -trimpath -ldflags="-s -w" -o bin/cluster.exe .
if ($LASTEXITCODE) {throw 'Windows build failed'}
$env:GOOS = "linux"
go build -trimpath -ldflags="-s -w" -o bin/cluster .
if ($LASTEXITCODE) {throw 'Linux build failed'}
# Agents Main hands out to other devices.
foreach ($t in 'linux/arm64','darwin/arm64','darwin/amd64','android/arm64') {
    $env:GOOS,$env:GOARCH=$t -split '/'
    go build -trimpath -ldflags="-s -w" -o "bin/cluster-$($env:GOOS)-$($env:GOARCH)" .
    if ($LASTEXITCODE) {throw "$t build failed"}
}
# The app for Android phones; needs the Android SDK and a JDK.
$env:GOOS=$null; $env:GOARCH=$null
go run ./android
if ($LASTEXITCODE) {
    if (Test-Path bin/orbita.apk) {throw 'APK build failed'}
    Write-Warning 'No bin/orbita.apk: the panel will offer only Termux for Android'
}
$env:GOOS="linux"; $env:GOARCH="amd64"
docker build -t local/cluster-node:1.11.0 .
if ($LASTEXITCODE) {throw 'Docker build failed'}
docker image save -o bin/cluster-amd64.tar local/cluster-node:1.11.0
if ($LASTEXITCODE) {throw 'Docker export failed'}

