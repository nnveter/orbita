$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath $PSScriptRoot
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"
# The release key pair (cluster release-key) signs the agents, and they accept
# only updates signed with it. Without the file builds are not signed.
$flags = '-s -w'
$keys = Join-Path $HOME '.orbita/release.env'
if (!$env:ORBITA_RELEASE_KEY -and (Test-Path -LiteralPath $keys)) {
    foreach ($line in Get-Content -LiteralPath $keys) {
        $name,$value = $line -split '=',2
        if ($name -in 'ORBITA_RELEASE_KEY','ORBITA_RELEASE_PUBLIC_KEY') {Set-Item "env:$name" $value}
    }
}
if ($env:ORBITA_RELEASE_PUBLIC_KEY) {$flags += " -X main.releaseKey=$env:ORBITA_RELEASE_PUBLIC_KEY"}
$env:GOOS="wasip1"
$env:GOARCH="wasm"
go build -trimpath -ldflags="-s -w" -o examples/sum.wasm ./examples/sum
if ($LASTEXITCODE) {throw 'WASI build failed'}
$env:GOARCH="amd64"
$env:GOOS = "windows"
go test ./...
if ($LASTEXITCODE) {throw 'go test failed'}
go build -trimpath -ldflags="$flags" -o bin/cluster.exe .
if ($LASTEXITCODE) {throw 'Windows build failed'}
$env:GOOS = "linux"
go build -trimpath -ldflags="$flags" -o bin/cluster .
if ($LASTEXITCODE) {throw 'Linux build failed'}
# Agents Main hands out to other devices.
foreach ($t in 'linux/arm64','darwin/arm64','darwin/amd64','android/arm64') {
    $env:GOOS,$env:GOARCH=$t -split '/'
    go build -trimpath -ldflags="$flags" -o "bin/cluster-$($env:GOOS)-$($env:GOARCH)" .
    if ($LASTEXITCODE) {throw "$t build failed"}
}
Remove-Item bin/agents.sig -ErrorAction SilentlyContinue
if ($env:ORBITA_RELEASE_KEY) {
    ./bin/cluster.exe sign-agents bin
    if ($LASTEXITCODE) {throw 'Signing failed'}
    $env:ORBITA_RELEASE_KEY=$null
}
# The app for Android phones; needs the Android SDK and a JDK.
$env:GOOS=$null; $env:GOARCH=$null
go run ./android
if ($LASTEXITCODE) {
    if (Test-Path bin/orbita.apk) {throw 'APK build failed'}
    Write-Warning 'No bin/orbita.apk: the panel will offer only Termux for Android'
}
$env:GOOS="linux"; $env:GOARCH="amd64"
docker build -t local/cluster-node:1.13.1 .
if ($LASTEXITCODE) {throw 'Docker build failed'}
docker image save -o bin/cluster-amd64.tar local/cluster-node:1.13.1
if ($LASTEXITCODE) {throw 'Docker export failed'}

