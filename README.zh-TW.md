# Rise of Eros 社群離線版

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [English](README.en.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

Rise of Eros（慾神幻想）的免費開源社群離線專案。使用原版客戶端連線至自己電腦上的伺服器，不連接官方線上服務或真實付款系統。

## 目前可以玩什麼？

- **基本可用**：副本、抽卡、裝備、GM 後台、外觀、開箱和蜜室。少部分特殊副本及部分副本獎勵、進度尚未完成。
- **仍在完善**：部分角色強化與養成已實作；部分任務頁面、成就與活躍度寶箱的領獎尚未完成。不以補齊所有周邊玩法為目標。
- 專案仍在早期階段，已有一批穩定可玩的基本功能。如遇嚴重問題，請到 [Issues](https://github.com/712123846456zcj/REros_Offline/issues) 回報，附上版本、所在頁面與重現步驟。

## 下載與啟動

**僅支援 Windows x64 PC。客戶端約 35 GB。不是手機版，真的不是——手機螢幕太小，操作不方便，所以沒做。**

首個整合發行版正在準備，發布後請到 [Releases](https://github.com/712123846456zcj/REros_Offline/releases) 下載。輕量發行包內含**離線啟動器、編譯完成的伺服器、客戶端補丁與簡明說明書**。約 35 GB 的原版客戶端壓縮檔需另行準備，不包含在發行包內。

1. 分別解壓縮發行包與原版客戶端，將 `RiseOfEros_client`、`RiseOfEros_Server` 和啟動器放在同一個英文路徑下，並依包內說明套用客戶端補丁。
2. 開啟 `RiseOfEros.OfflineLauncher.exe`，建立本機帳號或登入。
3. 按「進入遊戲」，啟動器會一鍵啟動本機伺服器和客戶端，無須手動開啟終端機。保留伺服器資料目錄即可保留本機存檔。

## 開發與設定

- `RiseOfEros_Server/`：需要 Go 1.27+，不依賴 CGO。在該目錄執行 `go build -o bin/riseofeseros.exe ./cmd/riseofeseros`。`configs/config.json` 設定資料目錄及監聽位址，預設只監聽本機；請勿將 GM 後台開放至公網。
- 公開原始碼僅包含伺服器。離線啟動器與客戶端補丁僅隨整合發行包提供，不納入 Git；啟動器只會找同層目錄中的 `RiseOfEros_client/RiseOfEros.exe` 和 `RiseOfEros_Server/riseofeseros.exe`，不用設定路徑。
- 單獨編譯原始碼不會安裝完整遊戲，仍需相容的補丁與伺服器啟動資料。儲存庫不含原版客戶端整包或個人存檔。

本專案與遊戲官方無關。遊戲素材與商標歸原權利人所有。
