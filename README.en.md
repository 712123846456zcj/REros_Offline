# Rise of Eros Community Offline Edition

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [English](README.en.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Русский](README.ru.md)

A free, open-source community project that lets the original Rise of Eros client connect to a server on your own PC. It does not connect to official online services or process real payments.

## What works today?

- **Generally playable:** stages, summoning, equipment, the GM panel, skins, opening reward boxes, and the Secret Chamber. Some special stages and some stage rewards and progression remain unsupported.
- **Still in progress:** some character upgrades already work, but reward claims on some mission tabs, achievements, and activity chests are incomplete. We are not aiming to recreate every side feature.
- This is an early-stage project with a stable set of core features. Please report serious problems in [Issues](https://github.com/712123846456zcj/REros_Offline/issues) with the version, the affected screen, and steps to reproduce.

## Download and play

**Windows x64 PC only. The full bundle is about 34 GB. Not a mobile version. Really, not a mobile version—the screen is too small, so we didn't make one.**

- [GitHub Releases v0.1.1](https://github.com/712123846456zcj/REros_Offline/releases/tag/v0.1.1): server-only release record and source, without the full offline cache or client files; for research and users preparing their own environment.
- [Baidu Pan (code: udv2)](https://pan.baidu.com/s/1tHfaLnnSWPFKojnQumHinQ?pwd=udv2): `RiseOfEros_Offline_0.1.1_full-patch_windows-x64.zip` is the **full offline patch** (about 4 GB, with `offline_cache` and `RiseOfEros_Server\data\offline_cdn` built in). If you already have the 0.1.0 full bundle, extract it over the bundle root to update. New players should first download the base bundle `RiseOfEros_Offline_0.1.0_windows-x64_full.zip` (original client included) in the same folder, then overlay this patch.

Apply the full offline patch by closing the game and launcher, then extracting every file/folder in the archive into the bundle root and overwriting existing files. The patch already includes `offline_cache`; on the first **Play** click, the launcher copies the roughly 4.3 GB cache into `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros` before starting the client. Keep `offline_cache` in the bundle root: if the local cache is cleared, it will be needed again.

1. Extract the bundle and keep `RiseOfEros_client`, `RiseOfEros_Server`, and the launcher in one folder with an English path. When updating an older bundle, overlay every file from the full-patch into the bundle root.
2. Open `RiseOfEros.OfflineLauncher.exe` and create or sign in to a local account.
3. Click **Play** to start both the local server and the client. No terminal is needed. Keep the server's data directory to preserve your saves. The launcher's **Stop server** button shuts down only the local server.

## Build and configure

- `RiseOfEros_Server/`: Go 1.27+, no CGO. Run `go build -o bin/riseofeseros.exe ./cmd/riseofeseros` from that directory. `configs/config.json` sets the data directory and bind addresses. Defaults are loopback-only; do not expose the GM panel to the internet.
- This repository publishes only the server source. The offline launcher and client patch are distributed with the bundle, not in Git. The launcher looks only for `RiseOfEros_client/RiseOfEros.exe` and `RiseOfEros_Server/riseofeseros.exe` next to itself; no path configuration is needed.
- Building from source does not install the complete game. A compatible client patch and server bootstrap data are still needed. The repository does not include the full original client or personal saves.

## Feedback and logs

Please report problems in [Issues](https://github.com/712123846456zcj/REros_Offline/issues) and include:

1. **Version**: release file name (for example `RiseOfEros_Offline_0.1.1_full-patch_windows-x64.zip`) and whether the full-patch is applied.
2. **Problem**: which page or action, steps to reproduce, screenshots.
3. **Logs** (attach both when possible):

| Log | Location | Notes |
|-----|----------|-------|
| Server log | `RiseOfEros_Server\launcher-server.log` | In the `RiseOfEros_Server` folder under the bundle root, written while the launcher runs the server; check here for server errors, port conflicts and failed routes. When starting the server from source it prints to the terminal. |
| Client log | `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros\Player.log` | Log of the current run; `Player-prev.log` in the same folder is the previous run. After a freeze or crash followed by a restart, include both. |

Open the client log folder with `Win + R` and paste `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros`.

- Drag the log files into the issue box (`.log` / `.txt`, or a `.zip`); if you prefer not to attach files, paste the last ~100 lines into a code block.
- For port conflicts, also paste the output of `netstat -ano | findstr "7777 8080 8082 8443"`.
- Logs may contain your local username or install path; take a quick look before posting.

This project is not affiliated with the game’s developers or publishers. Game assets and trademarks belong to their respective owners.
