<#
.SYNOPSIS
    万脉邮箱（Varmail）飞牛 fnOS 一键交叉编译、签名打包与权限修正脚本。

.EXAMPLE
    .\fnos\build-fpk.ps1
    .\fnos\build-fpk.ps1 -Platforms x86
    .\fnos\build-fpk.ps1 -NoSign
#>
[CmdletBinding()]
param(
    [ValidateSet("x86", "arm")]
    [string[]]$Platforms = @("x86", "arm"),

    [switch]$NoSign
)

$ErrorActionPreference = "Stop"

$repoRoot    = Split-Path -Parent $PSScriptRoot
$fnosDir     = $PSScriptRoot
$fpkDir      = Join-Path $fnosDir "fpk\varmail"
$manifestPath = Join-Path $fpkDir "manifest"
$binOut      = Join-Path $fpkDir "app\varmail"
$fnpackExe   = Join-Path $fnosDir "tools\fnpack.exe"
$fixfpkGo    = Join-Path $fnosDir "tools\fixfpk\main.go"
$certKey     = Join-Path $fnosDir "cert\developer.key"
$certCrt     = Join-Path $fnosDir "cert\developer.crt"
$outDir      = Join-Path $fnosDir "dist"

if (-not (Test-Path $fnpackExe)) {
    throw "未找到 fnpack.exe：$fnpackExe"
}
if (-not $NoSign) {
    if (-not (Test-Path $certKey) -or -not (Test-Path $certCrt)) {
        throw "未找到开发者签名证书（$certKey / $certCrt）；若仅做本地无签名测试请加 -NoSign"
    }
}

$utf8NoBom = [System.Text.UTF8Encoding]::new($false)

# 1. 确保所有 fnOS 脚本与配置为 LF 换行符
$lfTargets = @($manifestPath) +
    (Get-ChildItem -Path (Join-Path $fpkDir "cmd"), (Join-Path $fpkDir "wizard"), (Join-Path $fpkDir "config") -File).FullName
foreach ($f in $lfTargets) {
    $raw = [System.IO.File]::ReadAllText($f, $utf8NoBom)
    if ($raw.Contains("`r`n")) {
        Write-Host "==> 修正换行符为 LF: $f"
        [System.IO.File]::WriteAllText($f, $raw.Replace("`r`n", "`n"), $utf8NoBom)
    }
}

# 2. 读取 manifest 元信息并备份原文
$origManifest = [System.IO.File]::ReadAllText($manifestPath, $utf8NoBom)
if ($origManifest -notmatch '(?m)^appname=([^\r\n]+)') { throw "manifest 缺少 appname" }
$appName = $Matches[1].Trim()
if ($origManifest -notmatch '(?m)^version=([^\r\n]+)') { throw "manifest 缺少 version" }
$appVersion = $Matches[1].Trim()

New-Item -ItemType Directory -Force -Path $outDir | Out-Null

$archMap = @{
    "x86" = "amd64"
    "arm" = "arm64"
}

$builtFiles = @()
Push-Location $repoRoot
try {
    foreach ($plat in $Platforms) {
        $goarch = $archMap[$plat]
        Write-Host "`n================ 构建 $plat (linux/$goarch) ================" -ForegroundColor Cyan

        # 交叉编译 Linux 服务端二进制
        $prevGOOS = $env:GOOS; $prevGOARCH = $env:GOARCH; $prevCGO = $env:CGO_ENABLED
        try {
            $env:GOOS = "linux"
            $env:GOARCH = $goarch
            $env:CGO_ENABLED = "0"
            go build -trimpath -ldflags "-s -w" -o $binOut .
            if ($LASTEXITCODE -ne 0) { throw "go build ($goarch) 失败" }
        } finally {
            $env:GOOS = $prevGOOS; $env:GOARCH = $prevGOARCH; $env:CGO_ENABLED = $prevCGO
        }

        # 更新 manifest 的 platform 字段（保持 LF）
        $platManifest = [regex]::Replace($origManifest, '(?m)^platform=.*$', "platform=$plat").Replace("`r`n", "`n")
        [System.IO.File]::WriteAllText($manifestPath, $platManifest, $utf8NoBom)

        # 调用 fnpack build（输出到当前目录的 <appname>.fpk）
        $rawFpk = Join-Path $repoRoot "$appName.fpk"
        if (Test-Path $rawFpk) { Remove-Item -Force $rawFpk }

        if ($NoSign) {
            & $fnpackExe build --nosign --directory $fpkDir
        } else {
            & $fnpackExe build --key $certKey --cert $certCrt --directory $fpkDir
        }
        if ($LASTEXITCODE -ne 0 -or -not (Test-Path $rawFpk)) {
            throw "fnpack build ($plat) 失败"
        }

        # 使用 fixfpk 修正外层权限位并输出最终命名产物
        $finalFpk = Join-Path $outDir "$appName-$plat-$appVersion.fpk"
        go run $fixfpkGo $rawFpk $finalFpk
        if ($LASTEXITCODE -ne 0) { throw "fixfpk ($plat) 失败" }
        Remove-Item -Force $rawFpk

        $sizeMB = [math]::Round((Get-Item $finalFpk).Length / 1MB, 2)
        Write-Host "==> 已生成：$finalFpk ($sizeMB MB)" -ForegroundColor Green
        $builtFiles += $finalFpk
    }
} finally {
    # 恢复 manifest 原文（保持 platform=x86）
    [System.IO.File]::WriteAllText($manifestPath, $origManifest, $utf8NoBom)
    Pop-Location
}

Write-Host "`n================ 打包完成 ================" -ForegroundColor Green
foreach ($f in $builtFiles) {
    Write-Host "  - $f"
}
