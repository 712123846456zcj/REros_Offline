# 发行版构建脚本：交叉编译多平台二进制并打包到 dist\
# 用法：powershell -NoProfile -File .\scripts\release.ps1 -Version 0.1.0
# 产物（由 YG 手动创建 tag 并上传到 GitHub Release）：
#   dist\riseofeseros_<Version>_windows_amd64.zip
#   dist\riseofeseros_<Version>_linux_amd64.zip
param(
    [Parameter(Mandatory = $true)][string]$Version,
    [switch]$SkipLinux
)

$ErrorActionPreference = 'Stop'
. (Join-Path (Split-Path -Parent (Split-Path -Parent $PSScriptRoot)) 'tools\env.ps1')

$ServerDir = Split-Path -Parent $PSScriptRoot
$RepoRoot  = Split-Path -Parent $ServerDir
$DistDir   = Join-Path $ServerDir 'dist'
$StageRoot = Join-Path ([IO.Path]::GetTempPath()) ("re_eros_release_" + [guid]::NewGuid().ToString('N'))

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
    Copy-Item (Join-Path $ServerDir 'README.md') (Join-Path $stage 'Server_README.md')
    Copy-Item (Join-Path $RepoRoot 'README.md') (Join-Path $stage 'README.md')
    $docs = Join-Path $stage 'docs'
    New-Item -ItemType Directory -Force $docs | Out-Null
    Copy-Item (Join-Path $RepoRoot 'docs\*') $docs -Recurse -Force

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

Write-Host "done. next: YG creates tag v$Version and uploads dist zips to GitHub Release."
