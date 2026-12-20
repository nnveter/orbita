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
docker build -t local/cluster-node:1.3 .
if ($LASTEXITCODE) {throw 'Docker build failed'}
docker image save -o bin/cluster-amd64.tar local/cluster-node:1.3
if ($LASTEXITCODE) {throw 'Docker export failed'}

