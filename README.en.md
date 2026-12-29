# Rise of Eros Community Offline Edition

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [English](README.en.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

A free, open-source community project that lets the original Rise of Eros client connect to a server on your own PC. It does not connect to official online services or process real payments.

## What works today?

- **Generally playable:** stages, summoning, equipment, the GM panel, skins, opening reward boxes, and the Secret Chamber. Some special stages and some stage rewards and progression remain unsupported.
- **Still in progress:** some character upgrades already work, but reward claims on some mission tabs, achievements, and activity chests are incomplete. We are not aiming to recreate every side feature.
- This is an early-stage project with a stable set of core features. Please report serious problems in [Issues](https://github.com/712123846456zcj/REros_Offline/issues) with the version, the affected screen, and steps to reproduce.

## Download and play

**Windows x64 PC only. The client is about 35 GB. Not a mobile version. Really, not a mobile version—the screen is too small, so we didn't make one.**

The first bundled release is in preparation. Once published, get it from [Releases](https://github.com/712123846456zcj/REros_Offline/releases). The small bundle contains the **offline launcher, compiled server, client patch, and a quick-start guide**. You will need to obtain the roughly 35 GB original client archive separately; it is not included.

1. Extract the bundle and original client separately. Keep `RiseOfEros_client`, `RiseOfEros_Server`, and the launcher together in one folder with an English path, then apply the client patch as described in the included guide.
2. Open `RiseOfEros.OfflineLauncher.exe` and create or sign in to a local account.
3. Click **Play** to start both the local server and the client. No terminal is needed. Keep the server's data directory to preserve your saves.

## Build and configure

- `RiseOfEros_Server/`: Go 1.27+, no CGO. Run `go build -o bin/riseofeseros.exe ./cmd/riseofeseros` from that directory. `configs/config.json` sets the data directory and bind addresses. Defaults are loopback-only; do not expose the GM panel to the internet.
- This repository publishes only the server source. The offline launcher and client patch are distributed with the bundle, not in Git. The launcher looks only for `RiseOfEros_client/RiseOfEros.exe` and `RiseOfEros_Server/riseofeseros.exe` next to itself; no path configuration is needed.
- Building from source does not install the complete game. A compatible client patch and server bootstrap data are still needed. The repository does not include the full original client or personal saves.

This project is not affiliated with the game’s developers or publishers. Game assets and trademarks belong to their respective owners.
