# Агент Орбиты для Windows. Сценарий содержит ключ: не передавайте его посторонним.
# Повторный запуск обновляет установку. Права администратора не требуются.
& {
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$key = @KEY@
$base = @BASE@
$dir = if ($env:ORBITA_AGENT_HOME) { $env:ORBITA_AGENT_HOME } else { Join-Path $env:LOCALAPPDATA 'OrbitaAgent' }
$run = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
$utf8 = New-Object Text.UTF8Encoding $false
New-Item -ItemType Directory -Force $dir | Out-Null
[IO.File]::WriteAllText("$dir\uninstall.ps1", @'
# Останавливает агент и убирает автозапуск. Данные кластера остаются.
param([switch]$Quiet)
$dir = Split-Path -Parent $MyInvocation.MyCommand.Path
$run = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
$own = (Get-ItemProperty $run -ErrorAction SilentlyContinue).OrbitaAgent
if ($own -and $own.Contains("$dir\")) { Remove-ItemProperty $run OrbitaAgent }
Get-Process | Where-Object { $_.Path -and $_.Path.StartsWith("$dir\", [StringComparison]::OrdinalIgnoreCase) } | ForEach-Object {
  Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue
  $_.WaitForExit(10000) | Out-Null
}
Remove-Item "$dir\agent.pid", "$dir\agent.lock", "$dir\run.cmd", "$dir\cluster.exe*" -Force -ErrorAction SilentlyContinue
if (!$Quiet) { Write-Host "Агент удалён вместе с ключом. Журнал: $dir" }
'@, (New-Object Text.UTF8Encoding $true))
Write-Host 'Загрузка агента...'
try { Invoke-WebRequest -UseBasicParsing -Headers @{Authorization = "Bearer $key"} -Uri "$base/agent/windows-amd64" -OutFile "$dir\cluster.new.exe" }
catch { Write-Host "Не удалось загрузить агент с ${base}: $($_.Exception.Message)" -ForegroundColor Red; return }
powershell -NoProfile -ExecutionPolicy Bypass -File "$dir\uninstall.ps1" -Quiet
Move-Item -Force "$dir\cluster.new.exe" "$dir\cluster.exe"
[IO.File]::WriteAllText("$dir\run.cmd", @'
@CMD@
'@.Replace("`r`n", "`n").Replace("`n", "`r`n"), $utf8)
Set-ItemProperty $run OrbitaAgent "`"$dir\run.cmd`""
# Direct exchange needs an open port; only an administrator may open one.
$me = New-Object Security.Principal.WindowsPrincipal ([Security.Principal.WindowsIdentity]::GetCurrent())
if ($me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  Remove-NetFirewallRule -DisplayName 'Orbita agent' -ErrorAction SilentlyContinue
  New-NetFirewallRule -DisplayName 'Orbita agent' -Direction Inbound -Action Allow -Protocol TCP -Program "$dir\cluster.exe" | Out-Null
}
& "$env:ComSpec" /d /c "`"$dir\run.cmd`""
if ($LASTEXITCODE) { Write-Host "Агент не запустился, код $LASTEXITCODE" -ForegroundColor Red; return }
Write-Host 'Готово: агент запускается при входе в систему. Окно можно закрыть.'
Write-Host "Удаление: powershell -ExecutionPolicy Bypass -File `"$dir\uninstall.ps1`""
}
