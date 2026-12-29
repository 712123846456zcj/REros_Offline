# Rise of Eros 社区离线版

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [English](README.en.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

Rise of Eros（慾神幻想）的免费开源社区离线项目。用原版客户端连接自己电脑上的服务端，不接入官方在线服务或真实支付。

## 目前能玩什么？

- **基本可用**：副本、抽卡、装备、GM 后台、皮肤、开箱、蜜室。少量特殊副本及部分副本奖励、进度尚未实现。
- **还在完善**：部分角色强化与养成已实现；部分任务页、成就与活跃度宝箱的领奖还不完整。暂不追求补齐所有边缘玩法。
- 项目仍处于早期阶段，已经有一批稳定可玩的基础功能。遇到严重问题，请在 [Issues](https://github.com/712123846456zcj/REros_Offline/issues) 报告，附上版本、所在页面和复现步骤。

## 下载与启动

**仅支持 Windows x64 PC。客户端约 35 GB。不是手机版，不是手机版——手机屏幕太小，操作不方便，所以没做。**

首个整合发行版正在准备，发布后请到 [Releases](https://github.com/712123846456zcj/REros_Offline/releases) 下载。发行包保持轻量：内含**离线登录器、编译好的服务端、客户端补丁和简明说明书**。约 35 GB 的原版客户端压缩包须另行准备，不包含在发行包里。

1. 分别解压发行包和原版客户端，将 `RiseOfEros_client`、`RiseOfEros_Server` 和登录器放在同一个英文路径下，并按包内说明应用客户端补丁。
2. 打开 `RiseOfEros.OfflineLauncher.exe`，创建或登录本地账户。
3. 点击「进入游戏」，登录器会一键启动本地服务端和客户端。不用手动开终端；保留服务端的数据目录即可保留本地存档。

## 开发与配置

```powershell
# 服务端：Go 1.27+，纯 Go，无 CGO
cd RiseOfEros_Server
go build -trimpath -o bin/riseofeseros.exe ./cmd/riseofeseros
.\bin\riseofeseros.exe -config configs/config.json
```

- `RiseOfEros_Server/`：服务端源码。`configs/config.json` 设置 `data_dir`（相对于配置文件）与 HTTP、游戏探针、HTTPS API、GM 后台监听地址。默认仅监听本机；GM 后台不要对公网开放。
- 公开源码仅包含服务端。离线登录器与客户端补丁仅随整合发行包提供，不入 Git；登录器只认同级目录中的 `RiseOfEros_client/RiseOfEros.exe` 与 `RiseOfEros_Server/riseofeseros.exe`，不用配置路径。
- 从源码编译不等于安装完整游戏：还需要兼容的客户端补丁及服务端启动数据。Git 仓库不包含原版客户端整包或个人存档。

本项目与游戏官方无关。游戏素材和商标归原权利人所有。
