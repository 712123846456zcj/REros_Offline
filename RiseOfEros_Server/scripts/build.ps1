# 构建脚本：编译服务端到 bin\riseofeseros.exe
# 用法：. .\RiseOfEros_Server\scripts\build.ps1  （或在任意目录执行 powershell -File）
$ErrorActionPreference = 'Stop'
. (Join-Path (Split-Path -Parent (Split-Path -Parent $PSScriptRoot)) 'tools\env.ps1')

Push-Location (Split-Path -Parent $PSScriptRoot)
try {
    $out = Join-Path (Get-Location) 'bin\riseofeseros.exe'
    & go build -trimpath -ldflags "-s -w -X main.version=0.1.0-dev" -o $out .\cmd\riseofeseros
    if ($LASTEXITCODE -ne 0) { throw "go build failed: $LASTEXITCODE" }
    Write-Host "built: $out"
} finally {
    Pop-Location
}
