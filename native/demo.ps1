# Run in a new PowerShell process. Uses only disposable containers on localhost.
$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath $PSScriptRoot
$exe = Join-Path $PSScriptRoot 'bin\cluster.exe'
$image = 'local/cluster-node:1.12.0'
$tag = [Guid]::NewGuid().ToString('N').Substring(0,10)
$main = "cluster-demo-$tag"
$worker = "worker-demo-$tag"
$db = "postgres-demo-$tag"
$env:CLUSTER_ADMIN_TOKEN = & $exe key
$env:CLUSTER_WORKER_TOKEN = & $exe key
$env:CLUSTER_SERVER = $null
$windowsWorker = $null
$dbId = $null
$mainId = $null
$workerId = $null
try {
    # Main keeps its state in PostgreSQL. All containers share one network, so
    # the database is not published.
    $env:POSTGRES_PASSWORD = & $exe key
    $env:ORBITA_DATABASE_URL = "postgresql://postgres:$($env:POSTGRES_PASSWORD)@127.0.0.1:5432/postgres?sslmode=disable"
    $dbId = docker run --rm -d --name $db -p 127.0.0.1::8080 -e POSTGRES_PASSWORD postgres:17-alpine
    if ($LASTEXITCODE) {throw 'PostgreSQL failed to start'}
    for ($i=0; $i -lt 60; $i++) {
        docker exec $db pg_isready -q -h 127.0.0.1 -U postgres
        if (!$LASTEXITCODE) {break}
        Start-Sleep -Seconds 1
    }
    if ($i -eq 60) {throw 'PostgreSQL does not answer'}
    $mainId = docker run --rm -d --name $main --network "container:$db" -e ORBITA_DATABASE_URL -e CLUSTER_ADMIN_TOKEN -e CLUSTER_WORKER_TOKEN $image main -listen :8080
    if ($LASTEXITCODE) {throw 'Main failed to start'}
    $env:ORBITA_DATABASE_URL = $null
    $env:POSTGRES_PASSWORD = $null
    $addr = docker port $db 8080/tcp
    $env:CLUSTER_SERVER = "http://$addr"
    $workerId = docker run --rm -d --name $worker --network "container:$db" --cpus=2 --memory=512m --memory-swap=512m -e CLUSTER_WORKER_TOKEN $image worker -name docker-test -cpu 2 -memory-mib 512
    if ($LASTEXITCODE) {throw 'Docker worker failed to start'}
    $admin = $env:CLUSTER_ADMIN_TOKEN
    $env:CLUSTER_ADMIN_TOKEN = $null
    $windowsWorker = Start-Process -FilePath $exe -ArgumentList 'worker -name windows-test -cpu 23 -memory-mib 32768' -WindowStyle Hidden -PassThru
    $env:CLUSTER_ADMIN_TOKEN = $admin
    Start-Sleep -Seconds 2
    if ($windowsWorker.HasExited) {throw "Windows worker exited: $($windowsWorker.ExitCode)"}
    & $exe submit -target windows-test -cpu 23 -memory-mib 32768 -steps 5000000 | Out-Null
    if ($LASTEXITCODE) {throw 'Windows task failed to submit'}
    & $exe submit -target docker-test -cpu 2 -memory-mib 512 -steps 5000000 | Out-Null
    if ($LASTEXITCODE) {throw 'Docker task failed to submit'}
    for ($i=0; $i -lt 15; $i++) {
        Start-Sleep -Seconds 1
        $status = & $exe status | ConvertFrom-Json
        if (@($status.Jobs | Where-Object { $_.State -eq 'done' -and $_.Worker -eq $_.Target -and [math]::Abs($_.Pi - [math]::PI) -lt 0.000001 }).Count -eq 2) {break}
    }
    $status | ConvertTo-Json -Depth 6
    docker logs $worker
    if ($i -eq 15) {throw 'Demo timeout'}
    Write-Output 'PASS: Windows and Docker returned results'
} finally {
    if ($windowsWorker -and !$windowsWorker.HasExited) {Stop-Process -Id $windowsWorker.Id}
    if ($workerId) {docker stop -t 1 $workerId | Out-Null}
    if ($mainId) {docker stop -t 1 $mainId | Out-Null}
    if ($dbId) {docker stop -t 1 $dbId | Out-Null}
}

