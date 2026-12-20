param(
    [string]$CPU='max', [string]$MemoryMiB='max',
    [switch]$Interactive, [switch]$GPU, [switch]$Examples, [switch]$AllowCode
)
$ErrorActionPreference='Stop'
Set-Location -LiteralPath $PSScriptRoot
if ($Interactive) {
    $value=Read-Host 'Logical CPUs, Enter = all of them [max]'
    if ($value) { $CPU=$value }
    $value=Read-Host 'RAM MiB, Enter = all but a 2 GiB reserve [max]'
    if ($value) { $MemoryMiB=$value }
    $Examples=(Read-Host 'Enable example profiles (requires Python) [y/N]') -eq 'y'
    $GPU=(Read-Host 'Enable NVIDIA GPU 0 [y/N]') -eq 'y'
    $AllowCode=(Read-Host 'Run programs uploaded from the panel (trusted cluster only) [y/N]') -eq 'y'
}
$base='http://127.0.0.1:18080'
if (!(Test-Path -LiteralPath 'windows.env')) {
    if (!(Test-Path -LiteralPath 'main.env')) {throw 'Start the local Main first'}
    $key=((Get-Content -LiteralPath main.env | Where-Object { $_ -like 'CLUSTER_ADMIN_TOKEN=*' }) -split '=',2)[1]
    $headers=@{Authorization="Bearer $key"}
    $pair=Invoke-RestMethod -Uri "$base/action" -Method Post -Headers $headers -ContentType 'application/json' -Body '{"Action":"issue","Name":"Windows-PC"}'
    "CLUSTER_WORKER_TOKEN=$($pair.Token)" | Set-Content -Path windows.env -Encoding ascii
}
$env:CLUSTER_WORKER_TOKEN=(Get-Content -LiteralPath windows.env).Split('=')[1]
$flags=@('worker','-server',$base,'-name','Windows-PC','-cpu',$CPU,'-memory-mib',$MemoryMiB)
if ($Examples) { $flags+=@('-profiles','examples/profiles.json') }
if ($GPU) { $flags+='-gpu' }
if ($AllowCode) { $flags+='-allow-code' }
$binary='.\bin\cluster.exe'
if (Test-Path -LiteralPath '.\bin\cluster-1.3.exe') { $binary='.\bin\cluster-1.3.exe' }
& $binary @flags
exit $LASTEXITCODE
