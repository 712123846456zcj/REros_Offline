# Rise of Eros — Offline Server (Community)

Rise of Eros 的开源社区离线服务端（Online2Offline）与客户端接入工程。

- 目标：用 **Go** 实现服务端，原版客户端连接本地端完整游玩。
- 服务端：`RiseOfEros_Server/`（纯 Go，无 CGO）
- 客户端：`RiseOfEros_client/`
- 资料：`docs/`（帮助 / 攻略 / 道具 ID 静态表 / 协议规格 / 进度）
- 归档：`归档/`（便携 Go 工具链、原版文件、dump、抓包）

## 快速开始

```powershell
cd E:\REros-Offline
. .\tools\env.ps1
cd RiseOfEros_Server
go build -o bin\riseofeseros.exe .\cmd\riseofeseros
.\bin\riseofeseros.exe -config configs\config.json
```

- `http://127.0.0.1:8080/healthz` 健康检查
- `127.0.0.1:7777` 游戏协议探针（首包 hex 记录）

## 文档导航

- [`docs/01-项目总览.md`](docs/01-项目总览.md)
- [`docs/02-开发环境.md`](docs/02-开发环境.md)（便携 Go 1.27.5）
- [`docs/03-工作流路线图.md`](docs/03-工作流路线图.md)
- [`docs/04-客户端分析.md`](docs/04-客户端分析.md)
- [`docs/05-协议规格.md`](docs/05-协议规格.md)
- [`docs/06-功能清单与进度.md`](docs/06-功能清单与进度.md)

维护者约定见 [`AGENTS.md`](AGENTS.md)。
