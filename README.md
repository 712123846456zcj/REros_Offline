# Rise of Eros 社区离线服务端

Rise of Eros（慾神幻想）的社区开源离线服务端（Online2Offline），纯 Go 实现（无 CGO）。
目标：让玩家用自建本地服务端连接原版客户端继续游玩。非商业、免费、不接入真实支付渠道。

> **当前状态**：v0.1.x 为骨架版本 —— 仅提供 HTTP 健康检查与 TCP 协议探针，完整的账号/登录/业务接口仍在开发中。
> 发行版内容与用法以本 README 为准。

---

## 一、发行版游玩教程（玩家）

### 1. 下载

到本仓库的 **Releases** 页面下载对应平台的压缩包：

| 平台 | 文件 |
|------|------|
| Windows x64 | `riseofeseros_<版本>_windows_amd64.zip` |
| Linux x64 | `riseofeseros_<版本>_linux_amd64.zip` |

### 2. 解压

压缩包解压后包含：

```
riseofeseros.exe      服务端主程序（Linux 版为 riseofeseros）
config.json           配置文件
README.md             本教程
```

建议解压到**不含中文和空格**的目录，例如 `D:\RiseOfErosServer\`。

### 3. 启动

Windows（PowerShell 或 CMD）：

```powershell
cd D:\RiseOfErosServer
.\riseofeseros.exe -config .\config.json
```

Linux：

```bash
cd /opt/riseofeseros
chmod +x ./riseofeseros
./riseofeseros -config ./config.json
```

命令行参数：

| 参数 | 说明 | 默认值 |
|------|------|--------|
| `-config <路径>` | 配置文件路径（不存在时使用内置默认值） | `configs/config.json` |
| `-version` | 打印版本号后退出 | — |

按 `Ctrl+C` 优雅退出。

### 4. 验证服务已启动

控制台应出现类似日志：

```
level=INFO msg=starting version=0.1.0 config=config.json
level=INFO msg="http listening" addr=127.0.0.1:8080
level=INFO msg="game probe listening" addr=127.0.0.1:7777
```

浏览器或 curl 访问 `http://127.0.0.1:8080/healthz`，返回：

```json
{"status":"ok"}
```

### 5. 配置文件 `config.json`

```json
{
  "data_dir": "data",
  "http": { "addr": "127.0.0.1:8080" },
  "game": { "addr": "127.0.0.1:7777" },
  "log_level": "info",
  "probe_hex_limit": 256
}
```

| 字段 | 说明 | 默认值 |
|------|------|--------|
| `data_dir` | 存档与静态表根目录，相对路径以**配置文件所在目录**为基准 | `data` |
| `http.addr` | 管理/健康检查 HTTP 监听地址（仅本机访问用 `127.0.0.1`；要对外监听改 `0.0.0.0:8080`） | `127.0.0.1:8080` |
| `game.addr` | 游戏协议监听地址（当前为协议探针） | `127.0.0.1:7777` |
| `log_level` | 日志级别：`debug` / `info` / `warn` / `error` | `info` |
| `probe_hex_limit` | 探针日志单条最多打印的字节数 | `256` |

端口被占用时程序会直接报错退出，改 `http.addr` / `game.addr` 的端口即可。

### 6. 客户端接入

当前发行版**尚未提供客户端接入补丁/离线客户端**；客户端连接与游玩步骤将随协议实装后的版本一并发布在 Releases 中。

---

## 二、从源码构建（开发者）

环境要求：**Go 1.27 及以上**（见 `RiseOfEros_Server/go.mod`），纯标准库，无 CGO，无外部运行依赖。

```bash
git clone https://github.com/712123846456zcj/REros_Offline.git
cd REros_Offline/RiseOfEros_Server
go build -trimpath -ldflags "-s -w -X main.version=0.1.0-dev" -o bin/riseofeseros ./cmd/riseofeseros
./bin/riseofeseros -config configs/config.json
```

脚本（需 `go` 在 PATH 中）：

```powershell
# 本地构建 → bin\riseofeseros.exe
powershell -NoProfile -File .\scripts\build.ps1

# 发行版打包（交叉编译 windows/linux amd64）→ dist\riseofeseros_<版本>_<平台>.zip
powershell -NoProfile -File .\scripts\release.ps1 -Version 0.1.0
```

### 目录结构

```
RiseOfEros_Server/
  cmd/riseofeseros/     入口（-config / -version）
  internal/config/      配置加载（JSON）
  internal/app/         HTTP 管理面 + TCP 探针装配
  internal/protocol/    协议层（待实装）
  internal/game/        玩法逻辑（待实装）
  configs/config.json   默认配置
  scripts/build.ps1     本地构建脚本
  scripts/release.ps1   发行版打包脚本
```

---

## 三、声明

- 本项目为社区免费开源项目，仅在游戏官方停止服务后用于个人离线游玩与研究，不运营任何在线服务，不接入真实支付渠道。
- 本项目与游戏版权方、发行方无关；发行版不包含任何游戏客户端文件或游戏资源。
- 游戏内一切内容、素材、商标版权归原权利人所有。
