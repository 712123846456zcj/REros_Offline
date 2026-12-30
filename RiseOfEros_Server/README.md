# RiseOfEros_Server

Rise of Eros 社区离线服务端（纯 Go，标准库，无 CGO，单文件可移植运行）。

## 构建

```bash
go build -trimpath -ldflags "-s -w -X main.version=0.1.0-dev" -o bin/riseofeseros ./cmd/riseofeseros
```

或在仓库根目录：

```powershell
powershell -NoProfile -File .\RiseOfEros_Server\scripts\build.ps1
```

## 运行

```bash
./bin/riseofeseros -config configs/config.json
```

| 参数 | 说明 |
|------|------|
| `-config <路径>` | 配置文件（默认 `configs/config.json`；文件不存在则用内置默认值） |
| `-version` | 打印版本号后退出 |

启动后：

- HTTP 管理面 `http://127.0.0.1:8080/healthz` → `{"status":"ok"}`
- 游戏协议面 `127.0.0.1:7777`（当前为裸读探针：记录客户端首包 hex 到日志）

日志写到标准输出/标准错误：手工运行直接显示在终端；由 `RiseOfEros.OfflineLauncher.exe` 启动时，会被重定向写入与 `riseofeseros.exe` 同目录的 `launcher-server.log`。反馈问题时请附上该文件（或终端输出）。客户端日志在 `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros\Player.log`（上一次启动为同目录的 `Player-prev.log`）。

## 配置 `configs/config.json`

```json
{
  "data_dir": "../data",
  "http": { "addr": "127.0.0.1:8080" },
  "game": { "addr": "127.0.0.1:7777" },
  "log_level": "debug",
  "probe_hex_limit": 256
}
```

| 字段 | 说明 |
|------|------|
| `data_dir` | 存档/静态表根目录，相对路径以配置文件所在目录为基准 |
| `http.addr` | 管理面监听地址 |
| `game.addr` | 游戏协议监听地址 |
| `log_level` | `debug` / `info` / `warn` / `error` |
| `probe_hex_limit` | 探针日志最多打印的字节数 |

## 发行版打包

```powershell
powershell -NoProfile -File .\scripts\release.ps1 -Version 0.1.0
```

产物：`dist\\riseofeseros_<版本>_windows_amd64.zip`（仅 Windows x64；压缩包内含：主程序 + `config.json` + `README.md`）。

## 目录

```
cmd/riseofeseros/      入口（-config / -version）
internal/config/       配置加载（JSON）
internal/app/          HTTP + TCP 探针装配
internal/protocol/     协议层（待实装）
internal/game/         玩法逻辑（待实装）
configs/config.json    默认配置
scripts/build.ps1      构建脚本
scripts/release.ps1    发行版打包脚本
```
