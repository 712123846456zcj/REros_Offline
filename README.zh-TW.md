# Rise of Eros 社群離線版

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [English](README.en.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Русский](README.ru.md)

Rise of Eros（慾神幻想）的免費開源社群離線專案。使用原版客戶端連線至自己電腦上的伺服器，不連接官方線上服務或真實付款系統。

## 目前可以玩什麼？

- **基本可用**：副本、抽卡、裝備、GM 後台、外觀、開箱和蜜室。少部分特殊副本及部分副本獎勵、進度尚未完成。
- **仍在完善**：部分角色強化與養成已實作；部分任務頁面、成就與活躍度寶箱的領獎尚未完成。不以補齊所有周邊玩法為目標。
- 專案仍在早期階段，已有一批穩定可玩的基本功能。如遇嚴重問題，請到 [Issues](https://github.com/712123846456zcj/REros_Offline/issues) 回報，附上版本、所在頁面與重現步驟。

## 下載與啟動

**僅支援 Windows x64 PC。完整整合包約 34 GB。不是手機版，真的不是——手機螢幕太小，操作不方便，所以沒做。**

- [GitHub Releases v0.1.2](https://github.com/712123846456zcj/REros_Offline/releases/tag/v0.1.2)：僅伺服器發行記錄與原始碼，不含完整離線快取和用戶端，適合研究與自行準備環境的玩家。
- [百度網盤（提取碼 udv2）](https://pan.baidu.com/s/1tHfaLnnSWPFKojnQumHinQ?pwd=udv2)：`RiseOfEros_Offline_0.1.2_full-patch_windows-x64.zip` 是**全量離線補丁**（約 4 GB，內建 `offline_cache` 與 `RiseOfEros_Server\data\offline_cdn`）；已有 0.1.0 完整整合包的玩家解壓後覆蓋合併到整合包根目錄即可；新玩家請先下載同目錄的本體整合包 `RiseOfEros_Offline_0.1.0_windows-x64_full.zip`（已含原版用戶端），再覆蓋本補丁。

全量離線補丁安裝：先關閉遊戲和啟動器，把補丁壓縮檔內所有資料夾/檔案解壓縮到整合包根目錄並覆蓋同名檔案。補丁已內建 `offline_cache`；首次按「進入遊戲」時，啟動器會自動把約 4.3 GB 的 `offline_cache` 複製到 `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros`，複製完成後再啟動用戶端；之後斷網也能進入遊戲。請保留整合包根目錄下的 `offline_cache`，清理快取後還會再次用到。

1. 解壓縮後可得到 `RiseOfEros_client`、`RiseOfEros_Server` 和啟動器等檔案，放在同一英文路徑下；從舊整合包更新時，把 full-patch 裡的全部內容覆蓋到整合包根目錄即可。
2. 開啟 `RiseOfEros.OfflineLauncher.exe`，建立本機帳號或登入。
3. 按「進入遊戲」，啟動器會一鍵啟動本機伺服器和客戶端，無須手動開啟終端機。保留伺服器資料目錄即可保留本機存檔。啟動器上的「停止服務」按鈕可單獨關閉本機伺服器。

## 開發與設定

- `RiseOfEros_Server/`：需要 Go 1.27+，不依賴 CGO。在該目錄執行 `go build -o bin/riseofeseros.exe ./cmd/riseofeseros`。`configs/config.json` 設定資料目錄及監聽位址，預設只監聽本機；請勿將 GM 後台開放至公網。
- 公開原始碼僅包含伺服器。離線啟動器與客戶端補丁僅隨整合發行包提供，不納入 Git；啟動器只會找同層目錄中的 `RiseOfEros_client/RiseOfEros.exe` 和 `RiseOfEros_Server/riseofeseros.exe`，不用設定路徑。
- 單獨編譯原始碼不會安裝完整遊戲，仍需相容的補丁與伺服器啟動資料。儲存庫不含原版客戶端整包或個人存檔。

## 問題回報與日誌

遇到問題請在 [Issues](https://github.com/712123846456zcj/REros_Offline/issues) 回報，並附上以下資訊：

1. **版本**：發行包檔名（如 `RiseOfEros_Offline_0.1.2_full-patch_windows-x64.zip`）以及是否已覆蓋全量離線補丁。
2. **問題**：發生在哪個頁面/哪個操作、重現步驟、截圖。
3. **日誌**（盡量兩個都附上）：

| 日誌 | 位置 | 說明 |
|------|------|------|
| 伺服器日誌 | `RiseOfEros_Server\launcher-server.log` | 整合包根目錄下的 `RiseOfEros_Server` 資料夾內，由啟動器啟動伺服器時寫出；伺服器錯誤、連接埠衝突、介面異常都看這裡。從原始碼手動啟動伺服器時直接輸出在終端機。 |
| 用戶端日誌 | `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros\Player.log` | 本次執行的用戶端日誌；同目錄的 `Player-prev.log` 是上一次執行的日誌，卡死/閃退後重開過的請兩個都附上。 |

快速開啟用戶端日誌目錄：按 `Win + R`，貼上 `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros` 後按 Enter，即可看到 `Player.log` 與 `Player-prev.log`。

- 日誌檔案可直接拖進 Issue 輸入框（`.log` / `.txt`，或壓縮成 `.zip` 後拖入）；不便傳檔就把最後 100 行左右複製進程式碼區塊。
- 排查連接埠佔用時，可在命令提示字元執行 `netstat -ano | findstr "7777 8080 8082 8443"`，把輸出一起貼上。
- 日誌可能含有本機使用者名稱、安裝路徑等資訊，貼出前可自行檢查。

本專案與遊戲官方無關。遊戲素材與商標歸原權利人所有。
