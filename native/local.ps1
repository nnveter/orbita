param([switch]$Stop)
$ErrorActionPreference='Stop'
Set-Location -LiteralPath $PSScriptRoot
$compose=@('compose','-p','orbita','-f','compose.yaml','-f','local.yaml')
if ($Stop) {
    docker @compose down
    exit $LASTEXITCODE
}
if (!(Test-Path -LiteralPath 'main.env')) {
    $secret=& .\bin\cluster.exe key
    if (!$secret -or $secret.Length -lt 32) {throw 'Key generation failed'}
    "CLUSTER_ADMIN_TOKEN=$secret" | Set-Content -Encoding ascii -Path main.env
}
$secret=((Get-Content -LiteralPath main.env | Where-Object { $_ -like 'CLUSTER_ADMIN_TOKEN=*' }) -split '=',2)[1]
if (!$secret) {throw 'Check main.env'}
$image=docker image ls --quiet local/cluster-node:1.3
if (!$image) {
    docker load -i bin/cluster-amd64.tar
    if ($LASTEXITCODE) {throw 'Image import failed'}
}
docker compose -p orbita -f compose.yaml up -d main
if ($LASTEXITCODE) {throw 'Main could not start'}
$headers=@{Authorization="Bearer $secret"}
$url='http://127.0.0.1:18080'
function Read-OrbitaStatus {
    Invoke-RestMethod -Uri "$url/status" -Method Post -Headers $headers -ContentType 'application/json' -Body '{}'
}
for ($i=0;$i -lt 20;$i++) {
    try {$status=Read-OrbitaStatus;break} catch {Start-Sleep -Seconds 1}
}
if ($i -eq 20) {throw 'Main unavailable. Verify main.env and the local port.'}
if (!(Test-Path -LiteralPath 'local.env')) {
    if ($status.Keys -contains 'Docker-PC') {throw 'Revoke the existing Docker-PC key in Devices first.'}
    $pair=Invoke-RestMethod -Uri "$url/action" -Method Post -Headers $headers -ContentType 'application/json' -Body '{"Action":"issue","Name":"Docker-PC"}'
    "CLUSTER_WORKER_TOKEN=$($pair.Token)" | Set-Content -Path local.env -Encoding ascii
}
docker @compose up -d
if ($LASTEXITCODE) {throw 'Worker could not start'}
for ($i=0;$i -lt 40;$i++) {
    $status=Read-OrbitaStatus
    if ($status.Nodes.Name -contains 'Docker-PC') {break}
    Start-Sleep -Seconds 1
}
if ($i -eq 40) {throw 'No Docker-PC. If you revoked its key, move local.env away before restarting.'}
Write-Output "Main: $url"
Write-Output 'Login with the value after = in main.env'
$status.Nodes | Select-Object Name,OS,Total,Free
