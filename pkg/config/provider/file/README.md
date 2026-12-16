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

- `Watch(ctx, WatchOptions)` 監看設定檔所在目錄並以檔名過濾（同時支援原地寫入、寫暫存檔後原子 `rename`、編輯器備份 `rename`，以及 `..data` symlink 切換），每次重讀重新解析路徑。
- `WatchOptions.Debounce` 為最後一次相符事件後的尾端去抖動等待時間，非正數時預設為 `DefaultWatchDebounce`（2 秒）。
- 建立或加入監看失敗直接回傳 `error`；監看過程中的錯誤交由 `WatchOptions.Logger`（`*slog.Logger`）與 `WatchOptions.OnError` 回報，不使用標準 `log.Fatal` 或 `log.Println`。
- 取消 `ctx` 或呼叫 `Watch` 回傳的 `stop()` 會停止監看、關閉 `NotifyChange()` channel，並等候背景 goroutine 完全結束後 `stop()` 才返回。單一 `FileProvider` 實例僅支援一次 `Watch` 生命週期，停止後再次呼叫 `Watch` 會回傳錯誤。
- `WatchConfig()` 保留相容性，內部以 `context.Background()` 呼叫 `Watch`。
