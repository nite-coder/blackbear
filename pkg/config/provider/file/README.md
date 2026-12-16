# 文件檔案模組

## 讀取屬性的優先順序

有效順序依照下面排序，數字越小有效等級越高，如果檔案已經被找到將不會繼續往下找尋：

1. 工作目錄下的 `config` 子目錄
2. 工作目錄
3. 當前執行檔所在目錄下的 `config` 子目錄
4. 當前執行檔所在目錄

若使用 `AddPath` 指定搜尋目錄，則依加入順序尋找。

## 重讀與原子替換

- `Load()` 與 `LoadContent()` 會將內容解碼到新的 map，確認成功後才在同一把鎖內整份替換快取、原始內容（`Content()`）與雜湊；已從檔案移除的鍵在重讀後不再存在。
- 若新內容無法解碼（例如 YAML/JSON 語法錯誤），保留原本正常的快取與原始內容不變並回傳錯誤。
- 若檔案內容雜湊與上次相同，`Load()` 回傳 `nil`，監看模式不會發送變更事件。

## 目錄監看與生命週期

- `Watch(ctx, WatchOptions)` 不接受 `nil` `ctx`（傳入 `nil` 會回傳錯誤）。開始監看時會固定使用當下解析到的設定檔路徑（多個 `AddPath` 時不再於候選目錄間換檔），監看該路徑所在目錄並以檔名過濾（同時支援原地寫入、寫暫存檔後原子 `rename`、編輯器備份 `rename`，以及 `..data` symlink 切換），每次重讀依作業系統解析該路徑（含 symlink）。
- 設定檔本身被刪除或 `rename` 移走時，去抖動後讀檔失敗會回報錯誤並保留原有設定，同時繼續監看該目錄；檔案恢復後會重新載入並送出變更事件。
- 若被監看的目錄本身被刪除或底層 watcher 回報錯誤，會回報錯誤後結束本次監看（關閉 watcher、`NotifyChange()` 與 `Done()` channel），行程不結束；若刪目錄前檔案先被刪且已超過 `Debounce` 時間，會先多回報一次讀不到檔案的錯誤。要重新監看須建立新的 `FileProvider`。
- `WatchOptions.Debounce` 為最後一次相符事件後的尾端去抖動等待時間，非正數時預設為 `DefaultWatchDebounce`（2 秒）。
- 建立或加入監看失敗直接回傳 `error`；監看過程中的錯誤交由 `WatchOptions.Logger`（`*slog.Logger`）與 `WatchOptions.OnError` 回報，不使用標準函式庫的 `log` 套件結束行程或印出訊息。
- 取消 `ctx` 或呼叫 `Watch` 回傳的 `stop()` 只取消而不等待，在任何 goroutine（含 `OnError` 回呼內）呼叫皆立即返回；`OnError`／`Logger` 回報前會在鎖內確認尚未取消並釋放鎖再執行。若某次回報已在 `stop()` 返回前通過鎖內檢查（每個監看實例至多一次），該次仍會執行，語意與 `time.Timer.Stop`、`context.AfterFunc` 相同。
- `Watch` 的 `stop()` 只停止監看與產生新事件，不會擋住已經送進 `NotifyChange()` channel 的事件（已送進 `Configuration` 的事件需由 `config.AddProviderWithContext` 回傳的 `stop` 擋住）。
- `p.Done()` 僅在 `Watch` 成功啟動的監看 goroutine 完全結束（包含 `NotifyChange()` 與 watcher 關閉）後關閉；若從未呼叫 `Watch` 或 `Watch` 啟動失敗回傳錯誤，則 `p.Done()` 不會關閉。若要在回呼之外確定監看已結束，請等待 `p.Done()`。單一 `FileProvider` 實例僅支援一次 `Watch` 生命週期，執行中或停止後再次呼叫 `Watch` 會分別回傳錯誤。
- `WatchConfig()` 保留相容性，內部以 `context.Background()` 呼叫 `Watch`。
