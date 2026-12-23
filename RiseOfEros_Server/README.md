# RiseOfEros_Server

Rise of Eros 社区离线服务端（Go）。纯标准库起步、禁 CGO、便携运行。

## 构建

```powershell
cd E:\REros-Offline
. .\tools\env.ps1
cd RiseOfEros_Server
go build -o bin\riseofeseros.exe .\cmd\riseofeseros
```

## 运行

```powershell
.\bin\riseofeseros.exe -config configs\config.json
```

- HTTP 管理面 `http://127.0.0.1:8080/healthz`
- 游戏协议探针 `127.0.0.1:7777`（当前为裸读探针：接收首包并按 hex 打日志）

## 目录

```
cmd/riseofeseros/      入口（-config / -version）
internal/config/       配置加载（JSON）
internal/app/          HTTP + TCP 探针装配
internal/protocol/     协议层（待实装；先改 docs/05-协议规格.md）
internal/game/         玩法逻辑（待实装）
configs/config.json    默认配置
scripts/build.ps1      构建脚本
```

## 纪律

- 协议相关改动先在 `docs/05-协议规格.md` 落规格（含证据），再改代码。
- 功能完成度看 `docs/06-功能清单与进度.md` 的三轴状态。
