# Rise of Eros Community Offline Edition

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [English](README.en.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

A free, open-source community project that lets the original Rise of Eros client connect to a server on your own PC. It does not connect to official online services or process real payments.

## What works today?

- **Generally playable:** stages, summoning, equipment, the GM panel, skins, opening reward boxes, and the Secret Chamber. Some special stages and some stage rewards and progression remain unsupported.
- **Still in progress:** some character upgrades already work, but reward claims on some mission tabs, achievements, and activity chests are incomplete. We are not aiming to recreate every side feature.
- This is an early-stage project with a stable set of core features. Please report serious problems in [Issues](https://github.com/712123846456zcj/REros_Offline/issues) with the version, the affected screen, and steps to reproduce.

## Download and play

**Windows x64 PC only. The full bundle is about 34 GB. Not a mobile version. Really, not a mobile version—the screen is too small, so we didn't make one.**

- [GitHub Releases v0.1.0](https://github.com/712123846456zcj/REros_Offline/releases/tag/v0.1.0): lightweight release without the original client files.
- [Baidu Pan (code: udv2)](https://pan.baidu.com/s/1tHfaLnnSWPFKojnQumHinQ?pwd=udv2): `RiseOfEros_Offline_0.1.0_windows-x64_full.zip` is the full bundle (original client included). The `RiseOfEros_Offline_0.1.0-patch_windows-x64.zip` in the same folder is the **offline patch** required for true offline play.

Apply the offline patch by closing the game and launcher, then extracting every file/folder in the patch into the bundle root and overwriting existing files. On the first **Play** click, the launcher copies the roughly 4.3 GB `offline_cache` into `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros` before starting the client. Keep `offline_cache` in the bundle root: if the local cache is cleared, it will be needed again.

1. Extract the bundle and keep `RiseOfEros_client`, `RiseOfEros_Server`, and the launcher in one folder with an English path. If you use the lightweight release, supply the original client and apply the patch first; full-bundle users should then overlay the offline patch.
2. Open `RiseOfEros.OfflineLauncher.exe` and create or sign in to a local account.
3. Click **Play** to start both the local server and the client. No terminal is needed. Keep the server's data directory to preserve your saves. The launcher's **Stop server** button shuts down only the local server.

## Build and configure

- `RiseOfEros_Server/`: Go 1.27+, no CGO. Run `go build -o bin/riseofeseros.exe ./cmd/riseofeseros` from that directory. `configs/config.json` sets the data directory and bind addresses. Defaults are loopback-only; do not expose the GM panel to the internet.
- This repository publishes only the server source. The offline launcher and client patch are distributed with the bundle, not in Git. The launcher looks only for `RiseOfEros_client/RiseOfEros.exe` and `RiseOfEros_Server/riseofeseros.exe` next to itself; no path configuration is needed.
- Building from source does not install the complete game. A compatible client patch and server bootstrap data are still needed. The repository does not include the full original client or personal saves.

This project is not affiliated with the game’s developers or publishers. Game assets and trademarks belong to their respective owners.
