# 发行版构建脚本：交叉编译多平台二进制并打包到 dist\
# 用法：powershell -NoProfile -File .\scripts\release.ps1 -Version 0.1.0
# 产物（由维护者创建 tag 并上传到 GitHub Release）：
#   dist\riseofeseros_<Version>_windows_amd64.zip
#   dist\riseofeseros_<Version>_linux_amd64.zip
# 压缩包内容：主程序 + config.json + README.md（不含源码/内部资料）
param(
    [Parameter(Mandatory = $true)][string]$Version,
    [switch]$SkipLinux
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
    param([string]$Goos, [string]$Goarch, [string]$Ext)

    $stage = Join-Path $StageRoot "${Goos}_${Goarch}"
    New-Item -ItemType Directory -Force $stage | Out-Null

    $env:GOOS = $Goos
    $env:GOARCH = $Goarch
    $env:CGO_ENABLED = '0'
    $bin = Join-Path $stage ("riseofeseros$Ext")
    & go build -trimpath -ldflags "-s -w -X main.version=$Version" -o $bin .\cmd\riseofeseros
    if ($LASTEXITCODE -ne 0) { throw "go build failed ($Goos/$Goarch): $LASTEXITCODE" }

    Copy-Item (Join-Path $ServerDir 'configs\config.json') (Join-Path $stage 'config.json')
    Copy-Item (Join-Path $RepoRoot 'README.md') (Join-Path $stage 'README.md')

    $zip = Join-Path $DistDir ("riseofeseros_{0}_{1}_{2}.zip" -f $Version, $Goos, $Goarch)
    if (Test-Path $zip) { Remove-Item $zip -Force }
    Compress-Archive -Path (Join-Path $stage '*') -DestinationPath $zip -Force
    Write-Host "packaged: $zip"
}

try {
    Push-Location $ServerDir
    New-Package -Goos 'windows' -Goarch 'amd64' -Ext '.exe'
    if (-not $SkipLinux) { New-Package -Goos 'linux' -Goarch 'amd64' -Ext '' }
} finally {
    Remove-Item Env:GOOS, Env:GOARCH -ErrorAction SilentlyContinue
    Pop-Location
    if (Test-Path $StageRoot) { Remove-Item $StageRoot -Recurse -Force -ErrorAction SilentlyContinue }
}

Write-Host "done. next: create tag v$Version and upload dist zips to GitHub Release."
