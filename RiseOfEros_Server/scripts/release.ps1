# 发行版构建脚本：编译 Windows/amd64 二进制并打包到 dist\
# 用法：powershell -NoProfile -File .\scripts\release.ps1 -Version 0.1.0
# 产物（由维护者创建 tag 并上传到 GitHub Release）：
#   dist\riseofeseros_<Version>_windows_amd64.zip
# 压缩包内容：主程序 + config.json + README.md（不含源码/内部资料）
# 原版客户端仅支持 Windows，本项目只提供 Windows 服务端。
param(
    [Parameter(Mandatory = $true)][string]$Version
)

$ErrorActionPreference = 'Stop'

$ServerDir = Split-Path -Parent $PSScriptRoot
$RepoRoot  = Split-Path -Parent $ServerDir
$DistDir   = Join-Path $ServerDir 'dist'
$StageRoot = Join-Path ([IO.Path]::GetTempPath()) ("re_eros_release_" + [guid]::NewGuid().ToString('N'))

$envScript = Join-Path $RepoRoot 'tools\env.ps1'
if (Test-Path $envScript) { . $envScript }
if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw 'go not found in PATH. 请安装 Go 1.27+ 并加入 PATH。'
}

if ($Version -notmatch '^\d+\.\d+\.\d+$') { throw "版本号格式应为 X.Y.Z：$Version" }
if (-not (Test-Path $DistDir)) { New-Item -ItemType Directory -Force $DistDir | Out-Null }

function New-Package {
    $stage = Join-Path $StageRoot 'windows_amd64'
    New-Item -ItemType Directory -Force $stage | Out-Null

    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    $bin = Join-Path $stage 'riseofeseros.exe'
    & go build -trimpath -ldflags "-s -w -X main.version=$Version" -o $bin .\cmd\riseofeseros
    if ($LASTEXITCODE -ne 0) { throw "go build failed (windows/amd64): $LASTEXITCODE" }

    # 同步一份到 bin\，避免手工部署时误用上一次构建残留的旧 exe。
    $localBinDir = Join-Path $ServerDir 'bin'
    if (-not (Test-Path $localBinDir)) { New-Item -ItemType Directory -Force $localBinDir | Out-Null }
    Copy-Item $bin (Join-Path $localBinDir 'riseofeseros.exe') -Force

    Copy-Item (Join-Path $ServerDir 'configs\config.json') (Join-Path $stage 'config.json')
    Copy-Item (Join-Path $RepoRoot 'README.md') (Join-Path $stage 'README.md')

    $zip = Join-Path $DistDir ("riseofeseros_{0}_windows_amd64.zip" -f $Version)
    if (Test-Path $zip) { Remove-Item $zip -Force }
    Compress-Archive -Path (Join-Path $stage '*') -DestinationPath $zip -Force
    Write-Host "packaged: $zip"
}

try {
    Push-Location $ServerDir
    New-Package
} finally {
    Remove-Item Env:GOOS, Env:GOARCH -ErrorAction SilentlyContinue
    Pop-Location
    if (Test-Path $StageRoot) { Remove-Item $StageRoot -Recurse -Force -ErrorAction SilentlyContinue }
}

Write-Host "done. next: create tag v$Version and upload dist zip to GitHub Release."
