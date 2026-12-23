# Агент Орбиты в контейнере. Сценарий содержит ключ: не передавайте его посторонним.
# Повторный запуск обновляет образ и пересоздаёт контейнер, данные сохраняются.
& {
$ErrorActionPreference = 'Continue'
$ProgressPreference = 'SilentlyContinue'
$key = @KEY@
$base = @BASE@
$name = @CONTAINER@
$image = @IMAGE@
function Fail($text) { Write-Host $text -ForegroundColor Red }
if (!(Get-Command docker -ErrorAction SilentlyContinue)) { Fail 'Docker не найден'; return }
$arch = docker version --format '{{.Server.Arch}}' 2>$null
if ($LASTEXITCODE -or !$arch) { Fail 'Docker не запущен'; return }
$tmp = Join-Path $env:TEMP ('orbita-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory $tmp | Out-Null
try {
  Write-Host "Загрузка агента ($arch) и сборка образа..."
  try { Invoke-WebRequest -UseBasicParsing -Headers @{Authorization = "Bearer $key"} -Uri "$base/agent/docker-$arch" -OutFile "$tmp\image.tar" -ErrorAction Stop }
  catch { Fail "Не удалось загрузить агент с ${base}: $($_.Exception.Message)"; return }
  # Pipes of Windows PowerShell damage binary data, cmd passes the file as is.
  & "$env:ComSpec" /d /c "docker build -q -t $image - < `"$tmp\image.tar`"" | Out-Null
  if ($LASTEXITCODE) { Fail 'Образ не собран'; return }
  docker rm -f $name 2>$null | Out-Null
  $addrs = (Get-NetIPConfiguration -ErrorAction SilentlyContinue | Where-Object { $_.IPv4DefaultGateway }).IPv4Address.IPAddress -join ' '
  [IO.File]::WriteAllText("$tmp\env", "CLUSTER_WORKER_TOKEN=$key`nORBITA_HOST_ADDRS=$addrs`n", (New-Object Text.UTF8Encoding $false))
  $options = @(@RUN@)
  $agent = @(@ARGS@)
  $publish = @PUBLISH@
  # Main on this computer runs in a container of another name: go through the host.
  if (@OTHER@) {
    docker inspect orbita-main 2>$null | Out-Null
    if ($LASTEXITCODE) { $options = @(@RUN2@); $agent = @(@ARGS2@); $publish = $true }
  }
  $options = @('run', '-d', '--name', $name, '--restart', 'unless-stopped', '-v', '/etc/machine-id:/etc/host-machine-id:ro', '--env-file', "$tmp\env") + $options
  $ok = $false
  # Port 8791 serves the direct exchange; another agent may already have it.
  if ($publish) { docker @options -p 8791:8791 $image @agent 2>$null | Out-Null; $ok = !$LASTEXITCODE }
  if (!$ok) { docker rm -f $name 2>$null | Out-Null; docker @options $image @agent | Out-Null; $ok = !$LASTEXITCODE }
  if (!$ok) { Fail 'Контейнер не запущен'; return }
  Write-Host "Готово: контейнер $name работает и запускается вместе с Docker."
  Write-Host "Журнал: docker logs $name. Удаление: docker rm -f $name"
} finally { Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue }
}
