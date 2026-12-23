# 构建脚本：编译服务端到 bin\riseofeseros.exe
# 用法：powershell -NoProfile -File .\scripts\build.ps1
# 需要 go 在 PATH 中（或本地有仓库级 tools\env.ps1 便携环境时会自动激活）
$ErrorActionPreference = 'Stop'

$ServerDir = Split-Path -Parent $PSScriptRoot
$RepoRoot  = Split-Path -Parent $ServerDir
$envScript = Join-Path $RepoRoot 'tools\env.ps1'
if (Test-Path $envScript) { . $envScript }

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw 'go not found in PATH. 请安装 Go 1.27+ 并加入 PATH。'
}

Push-Location $ServerDir
try {
    $out = Join-Path $ServerDir 'bin\riseofeseros.exe'
    & go build -trimpath -ldflags "-s -w -X main.version=0.1.0-dev" -o $out .\cmd\riseofeseros
    if ($LASTEXITCODE -ne 0) { throw "go build failed: $LASTEXITCODE" }
    Write-Host "built: $out"
} finally {
    Pop-Location
}
