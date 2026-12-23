@echo off
chcp 65001 >nul
rem Агент Орбиты. Файл содержит ключ: не передавайте его посторонним.
set "CLUSTER_WORKER_TOKEN=@KEY@"
cd /d "%~dp0"
"%~dp0cluster.exe" @ARGS@ -detach
