# Rise of Eros 社区离线版

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [English](README.en.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Русский](README.ru.md)

Rise of Eros（慾神幻想）的免费开源社区离线项目。用原版客户端连接自己电脑上的服务端，不接入官方在线服务或真实支付。

## 目前能玩什么？

- **基本可用**：副本、抽卡、装备、GM 后台、皮肤、开箱、蜜室。少量特殊副本及部分副本奖励、进度尚未实现。
- **还在完善**：部分角色强化与养成已实现；部分任务页、成就与活跃度宝箱的领奖还不完整。暂不追求补齐所有边缘玩法。
- 项目仍处于早期阶段，已经有一批稳定可玩的基础功能。遇到严重问题，请在 [Issues](https://github.com/712123846456zcj/REros_Offline/issues) 报告，附上版本、所在页面和复现步骤。

## 下载与启动

**仅支持 Windows x64 PC。完整整合包约 34 GB。不是手机版，不是手机版——手机屏幕太小，操作不方便，所以没做。**

- [GitHub Releases v0.1.2](https://github.com/712123846456zcj/REros_Offline/releases/tag/v0.1.2)：仅服务端发行记录与源码，不含完整离线缓存和客户端，适合研究与自行准备环境的玩家。
- [百度网盘（提取码 udv2）](https://pan.baidu.com/s/1tHfaLnnSWPFKojnQumHinQ?pwd=udv2)：`RiseOfEros_Offline_0.1.2_full-patch_windows-x64.zip` 是**全量离线补丁**（约 4 GB，内置 `offline_cache` 与 `RiseOfEros_Server\data\offline_cdn`）；已有 0.1.0 完整整合包的玩家解压后覆盖合并到整合包根目录即可；新玩家请先下载同目录的本体整合包 `RiseOfEros_Offline_0.1.0_windows-x64_full.zip`（已含原版客户端），再覆盖本补丁。

全量离线补丁安装：先关闭游戏和启动器，把补丁压缩包里的所有文件夹/文件解压到整合包根目录并覆盖同名文件。补丁已内置 `offline_cache`；首次点击「进入游戏」时，启动器会自动把约 4.3 GB 的 `offline_cache` 复制到 `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros`，复制完成后再启动客户端；之后断网也能进入游戏。请保留整合包根目录下的 `offline_cache`，清理缓存后还会再次用到。

1. 解压后可得到 `RiseOfEros_client`、`RiseOfEros_Server` 和启动器等文件，放在同一英文路径下；从旧整合包更新时，把 full-patch 里的全部内容覆盖到整合包根目录即可。
2. 打开 `RiseOfEros.OfflineLauncher.exe`，创建或登录本地账户。
3. 点击「启动服务」手动启动本地服务端，再点击「进入游戏」启动客户端。不用手动开终端；保留服务端的数据目录即可保留本地存档。启动器上的「停止服务」按钮可单独关闭本地服务端。
4. 启动器「高级维护」提供「解决端口占用」（列出占用项目端口的程序，二次确认后强制结束）与「导出日志」（把服务端日志和客户端 `Player.log` 打包为 zip 另存）。

## 开发与配置

```powershell
# 服务端：Go 1.27+，纯 Go，无 CGO
cd RiseOfEros_Server
go build -trimpath -o bin/riseofeseros.exe ./cmd/riseofeseros
.\bin\riseofeseros.exe -config configs/config.json
```

- `RiseOfEros_Server/`：服务端源码。`configs/config.json` 设置 `data_dir`（相对于配置文件）与 HTTP、游戏探针、HTTPS API、GM 后台监听地址。默认仅监听本机；GM 后台不要对公网开放。
- 公开源码仅包含服务端。离线启动器与客户端补丁仅随整合发行包提供，不入 Git；启动器只认同级目录中的 `RiseOfEros_client/RiseOfEros.exe` 与 `RiseOfEros_Server/riseofeseros.exe`，不用配置路径。
- 从源码编译不等于安装完整游戏：还需要兼容的客户端补丁及服务端启动数据。Git 仓库不包含原版客户端整包或个人存档。

## 反馈问题与日志

遇到问题请在 [Issues](https://github.com/712123846456zcj/REros_Offline/issues) 反馈，并附上以下信息：

1. **版本**：发行包文件名（如 `RiseOfEros_Offline_0.1.2_full-patch_windows-x64.zip`）以及是否已覆盖全量离线补丁。
2. **问题**：出现在哪个页面/哪个操作、复现步骤、截图。
3. **日志**（尽量两个都带上）：

| 日志 | 位置 | 说明 |
|------|------|------|
| 服务端日志 | `RiseOfEros_Server\launcher-server.log` | 整合包根目录下的 `RiseOfEros_Server` 文件夹里，由启动器启动服务端时写出；服务端报错、端口冲突、接口异常都看这里。从源码手工启动服务端时直接输出在终端。 |
| 客户端日志 | `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros\Player.log` | 本次运行的客户端日志；同目录的 `Player-prev.log` 是上一次运行的日志，卡死/闪退后重启过的请两个都带上。 |

快速打开客户端日志目录：按 `Win + R`，粘贴 `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros` 回车，即可看到 `Player.log` 和 `Player-prev.log`。

- 日志文件可以直接拖进 Issue 输入框（`.log` / `.txt`，或压缩成 `.zip` 后拖入）；不方便传文件就把最后 100 行左右复制进代码块。
- 排查端口占用时，可打开启动器「高级维护」→「解决端口占用」查看占用程序，或在命令提示符运行 `netstat -ano | findstr "7777 8080 8082 8443"` 把输出贴上来。
- 两份日志可用启动器「高级维护」→「导出日志」直接打包为 zip 另存。
- 日志里可能带有本机用户名、安装路径等信息，贴之前可自行检查。

本项目与游戏官方无关。游戏素材和商标归原权利人所有。
