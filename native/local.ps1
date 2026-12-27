param([switch]$Stop, [switch]$PrepareDatabase)
$ErrorActionPreference='Stop'
Set-Location -LiteralPath $PSScriptRoot
$compose=@('compose','-p','orbita','-f','compose.yaml','-f','local.yaml')
if ($Stop) {
    docker @compose down
    exit $LASTEXITCODE
}
function New-OrbitaKey {
    $value=& .\bin\cluster.exe key
    if ($LASTEXITCODE -or $value -cnotmatch '^[A-Za-z0-9]{32,}$') {throw 'Key generation failed'}
    return $value
}
$hasMain=Test-Path -LiteralPath 'main.env' -PathType Leaf
$hasPostgres=Test-Path -LiteralPath 'postgres.env' -PathType Leaf
$hasWorker=Test-Path -LiteralPath 'local.env' -PathType Leaf
if (!$hasMain -or !$hasPostgres) {
    $volumes=@(docker volume ls --format '{{.Name}}')
    if ($LASTEXITCODE) {throw 'Cannot check existing Orbita volumes.'}
}
if (!$hasMain) {
    if ($hasWorker -or $hasPostgres -or (Test-Path -LiteralPath 'database.env') -or
        $volumes -contains 'orbita_queue' -or $volumes -contains 'orbita_agentdata' -or $volumes -contains 'orbita_pgdata') {
        throw 'Restore main.env from the original Orbita installation. Generating a different administrator key could make saved credentials unreadable.'
    }
    $secret=New-OrbitaKey
    # Notifications and folders Main makes are in the language of Windows.
    $lang=if((Get-UICulture).TwoLetterISOLanguageName -eq 'ru'){'ru'}else{'en'}
    "CLUSTER_ADMIN_TOKEN=$secret","ORBITA_LANG=$lang" | Set-Content -Encoding ascii -Path main.env
}
$secret=((Get-Content -LiteralPath main.env | Where-Object { $_ -like 'CLUSTER_ADMIN_TOKEN=*' }) -split '=',2)[1]
if (!$secret) {throw 'Check main.env'}
if (Select-String -Quiet -LiteralPath main.env -Pattern '^ORBITA_DATABASE_URL=.+') {
    throw 'main.env already points to a database. Start Main directly to use that PostgreSQL connection. Local Compose manages its own database.'
}
$image=docker image ls --quiet local/cluster-node:1.12.2
if (!$image) {
    docker load -i bin/cluster-amd64.tar
    if ($LASTEXITCODE) {throw 'Image import failed'}
    if (!(docker image ls --quiet local/cluster-node:1.12.2)) {throw 'Expected the Orbita 1.12.2 image. Check bin/cluster-amd64.tar.'}
}
if (!$hasPostgres) {
    if ($volumes -contains 'orbita_pgdata' -or (Test-Path -LiteralPath 'database.env')) {
        throw 'Restore postgres.env from the original Orbita installation. The existing database credentials will not be replaced.'
    }
    @("POSTGRES_PASSWORD=$(New-OrbitaKey)", "ORBITA_PG_PASSWORD=$(New-OrbitaKey)") |
        Set-Content -Encoding ascii -Path postgres.env
}
$password=((Get-Content -LiteralPath postgres.env | Where-Object { $_ -like 'ORBITA_PG_PASSWORD=*' }) -split '=',2)[1]
if ($password -cnotmatch '^[A-Za-z0-9]{32,}$') {throw 'Check postgres.env'}
$connection="ORBITA_DATABASE_URL=postgresql://orbita:$password@postgres:5432/orbita?sslmode=disable"
if (!(Test-Path -LiteralPath 'database.env')) {
    $connection | Set-Content -Encoding ascii -Path database.env
} elseif ((Get-Content -LiteralPath database.env -Raw).Trim() -cne $connection) {
    throw 'Check that database.env and postgres.env belong to the same installation.'
}
if ($PrepareDatabase) {
    docker compose -p orbita -f compose.yaml up -d --wait postgres
    if ($LASTEXITCODE) {throw 'PostgreSQL could not start'}
    exit 0
}
if ($hasWorker) {
    # Recreate the worker together with Main: it shares Main's network
    # namespace and reuses its device key and persistent data volume.
    docker @compose up -d
} else {
    docker compose -p orbita -f compose.yaml up -d main
}
if ($LASTEXITCODE) {throw 'Orbita could not start'}
$url='http://127.0.0.1:18080'
$deadline=[DateTime]::UtcNow.AddMinutes(5)
do {
    try {
        $health=Invoke-RestMethod -Uri "$url/healthz" -UseBasicParsing -TimeoutSec 5 -MaximumRedirection 0
        break
    } catch {
        if ($_.Exception.Response -and [int]$_.Exception.Response.StatusCode -eq 404) {
            throw 'The server on port 18080 has no Orbita 1.12.2 health endpoint. Check the running Main version.'
        }
        if ([DateTime]::UtcNow -ge $deadline) {
            throw 'Main unavailable. Check docker logs orbita-main for migration status and verify main.env and the local port.'
        }
        Start-Sleep -Seconds 1
    }
} while ($true)
if ($health.Version -cne '1.12.2' -or $health.Database -cne 'PostgreSQL') {
    throw 'Expected Orbita 1.12.2 with PostgreSQL on port 18080. Verify the running image and database configuration.'
}
if (!$hasWorker) {
    # Only provisioning a new worker needs an authenticated request.
    $headers=@{Authorization="Bearer $secret"}
    try {
        $pair=Invoke-RestMethod -Uri "$url/action" -Method Post -Headers $headers -ContentType 'application/json' -Body '{"Action":"issue","Name":"Docker-PC"}' -UseBasicParsing -MaximumRedirection 0
    } catch {
        $response=$_.Exception.Response
        if ($response -and [int]$response.StatusCode -eq 401) {
            if ($response.Headers -is [System.Net.WebHeaderCollection]) {
                $twoFactor=$response.Headers['X-Orbita-2FA'] -eq 'required'
            } else {
                $twoFactor=$response.Headers.Contains('X-Orbita-2FA')
            }
            if ($twoFactor) {
                throw "Two-step login is enabled. Restore local.env or sign in at $url with your code, issue a key for Docker-PC in Devices and save CLUSTER_WORKER_TOKEN=<key> in local.env. Run start.cmd again."
            }
            throw 'Main rejected the administrator key. Check main.env.'
        }
        throw "Cannot issue a Docker-PC key. Restore the original local.env or check Devices at $url for an existing key."
    }
    if (!$pair.Token) {throw 'Main returned no device key.'}
    "CLUSTER_WORKER_TOKEN=$($pair.Token)" | Set-Content -Path local.env -Encoding ascii
    docker @compose up -d
    if ($LASTEXITCODE) {throw 'Worker could not start'}
}
$worker=docker @compose ps --status running --quiet agent
if ($LASTEXITCODE -or !$worker) {throw 'Docker-PC is not running. Check the agent logs and local.env.'}
Write-Output "Orbita 1.12.2 (PostgreSQL): $url"
Write-Output 'Docker-PC container is running. Check Devices in the panel to verify the connection.'
