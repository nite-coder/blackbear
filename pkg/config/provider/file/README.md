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

## 嚴格 YAML 解碼（`DecodeStrict`）

- `DecodeStrict(target any) error` 以 `go.yaml.in/yaml/v4` `Decoder`（`KnownFields(true)`）將最近一次成功載入的原始內容嚴格解碼至 `target`，保留 `yaml` tag、`,inline`、自訂 `UnmarshalYAML`、型別嚴格性與含行號的錯誤訊息；內容為 JSON 時亦使用同一 YAML 解碼器（YAML 為 JSON 的超集）。
- 支援以 `*yaml.Node` 為目標取得節點樹，供呼叫端檢查文件是否為 mapping 及檔案明寫的鍵。
- 尚未有任何成功載入紀錄（包含首次 `Load()`/`LoadContent()` 失敗）時呼叫會回傳 `file.ErrNotLoaded`；`target` 不是非 `nil` 指標（包含 untyped `nil`、typed `nil` 指標與非指標值）時回傳錯誤，皆不 panic。內容為空或僅含空白／註解（YAML 解碼器回傳 `io.EOF`）時不報錯且保留 `target` 原值不動。
- 讀取內容時以 `rwMutex` 讀鎖取得最近一次成功內容的複本後立即放鎖再解碼（`UnmarshalYAML` 不在鎖內執行），可與 `Watch` 並行並讀取重讀後的新內容，且不影響 `Get()`、`Content()` 與 `config.Scan`／`ScanStrict` 的既有行為。

## 目錄監看與生命週期

- `Watch(ctx, WatchOptions)` 不接受 `nil` `ctx`（傳入 `nil` 會回傳錯誤）。開始監看時會固定使用當下解析到的設定檔路徑（多個 `AddPath` 時不再於候選目錄間換檔），並以 `filepath.EvalSymlinks` 解析設定檔路徑，同時監看連結所在目錄與解析後目標所在目錄（相同目錄時只監看一個）。連結目錄中發生連結檔名、`..data` 事件，或使解析結果改變的 `Create`/`Rename`/`Remove` 事件時會重新解析（連結目錄內其他無關檔案的純 `Write` 事件不會觸發重新解析），若目標目錄改變則先加入新目標目錄成功後才更新目標路徑與目標目錄狀態並移除舊目標目錄、排一次重讀；若加入新目標目錄失敗則回報一次錯誤、標為未就緒並於下一個事件重試。只有解析後目標本就位於連結所在目錄（`sameDir`）或另行監看的目標目錄內，檔名等於解析後目標檔名的事件才會排一次重讀（支援同目錄不同檔名 symlink、跨目錄 symlink、原子 `rename`、編輯器備份 `rename`、`..data` 切換與換連結後直接改新目標檔）。每次重讀照舊由作業系統解析連結路徑。
- 當開始監看時的設定檔路徑為 symlink，連結目錄事件觸發當下重新解析失敗（例如連結暫時不存在）時，會立即透過 `Logger`/`OnError` 回報一次錯誤、維持原有監看目錄與設定不變且不排程重讀，並繼續監看等待下一個事件再重新解析；若開始監看時為一般檔案，檔案被刪除或 `rename` 移走時仍照去抖動後讀檔失敗才回報錯誤（使編輯器兩段式 `rename` 不致因短暫空窗誤報錯）。去抖動後讀檔失敗時會回報錯誤並保留原有設定同時繼續監看，檔案或連結恢復後會重新解析、載入並送出變更事件。
- 只有連結所在目錄本身被刪除／改名、底層 watcher 回報非溢出錯誤，或在 `ctx` 未取消下底層 watcher 的 `Events()`／`Errors()` 通道意外關閉（`!ok`）時，才會透過 `Logger`/`OnError` 回報一次包裝了 `file.ErrWatchEnded` 的致命錯誤並結束本次監看（寫入結束原因、關閉 watcher、`NotifyChange()` 與 `Done()` channel，行程不結束）；其中連結所在目錄被刪除／改名回報 `config: watch ended: watch directory removed: <dir>`，非溢出 watcher 錯誤以 `fmt.Errorf("%w: %w", ErrWatchEnded, err)` 保留底層原因，通道意外關閉回報 `config: watch ended: watcher closed`。若另行監看的目標目錄被移除／改名，會回報一次未包裝 `ErrWatchEnded` 的錯誤並將其記為未監看、監看不結束，之後於連結目錄發生 `Create`/`Rename`/`Remove`（或連結檔名、`..data`）事件或溢出重新解析時，若目標目錄已恢復則重新加入監看並排一次重讀。若底層 watcher 回報 `fsnotify.ErrEventOverflow`，會回報一次未包裝 `ErrWatchEnded` 的錯誤並重新解析 symlink：解析成功且加入新目標目錄成功則排一次重讀並繼續監看；若加入新目標目錄失敗，或開始監看時設定檔路徑為 symlink 且重新解析失敗，則回報未包裝 `ErrWatchEnded` 的錯誤且**不排程重讀**、繼續監看等待下一個事件；若開始監看時為一般檔案且重新解析失敗，仍照去抖動後讀檔規則排一次重讀，不重建 watcher。所有監看仍繼續的錯誤（含重讀失敗、暫時解析失敗、獨立目標目錄被刪與 `ErrEventOverflow`）皆不包裝 `ErrWatchEnded`。要於監看結束後重新監看須建立新的 `FileProvider`。
- `WatchOptions.Debounce` 為最後一次相符事件後的尾端去抖動等待時間，非正數時預設為 `DefaultWatchDebounce`（2 秒）。
- 建立或加入監看失敗直接回傳 `error`；監看過程中的錯誤交由 `WatchOptions.Logger`（`*slog.Logger`）與 `WatchOptions.OnError` 回報，不使用標準函式庫的 `log` 套件結束行程或印出訊息。
- 取消 `ctx` 或呼叫 `Watch` 回傳的 `stop()` 只取消而不等待，在任何 goroutine（含 `OnError` 回呼內）呼叫皆立即返回；`OnError`／`Logger` 回報前會在鎖內確認尚未取消並釋放鎖再執行。若某次回報已在 `stop()` 返回前通過鎖內檢查（每個監看實例至多一次），該次仍會執行，語意與 `time.Timer.Stop`、`context.AfterFunc` 相同。
- `Watch` 的 `stop()` 只停止監看與產生新事件，不會擋住已經送進 `NotifyChange()` channel 的事件（已送進 `Configuration` 的事件需由 `config.AddProviderWithContext` 回傳的 `stop` 擋住）。
- `p.Done()` 僅在 `Watch` 成功啟動的監看 goroutine 完全結束（包含結束原因寫入、`NotifyChange()` 與 watcher 關閉）後關閉；若從未呼叫 `Watch` 或 `Watch` 啟動失敗回傳錯誤，則 `p.Done()` 不會關閉。若要在回呼之外確定監看已結束，請等待 `p.Done()`。單一 `FileProvider` 實例僅支援一次 `Watch` 生命週期，執行中或停止後再次呼叫 `Watch` 會分別回傳錯誤。
- `p.WatchErr()` 會在 `p.Done()` 關閉前（含尚未啟動、啟動失敗與 `OnError` 執行當下）一律回傳 `nil`；待 `p.Done()` 關閉後可無競態地讀取結束原因：若因呼叫 `stop()` 或取消 `ctx` 結束（包含 `stop()` 在鎖內檢查勝過並發致命事件時）回傳 `nil`；若因上述致命事件結束（含 `OnError` 收到致命錯誤後才在回呼內呼叫 `stop()`）則回傳包裝了 `file.ErrWatchEnded` 的同一個錯誤（`errors.Is(err, file.ErrWatchEnded)` 為真，且對非溢出 watcher 錯誤亦保留底層原因）。
- `WatchConfig()` 保留相容性，內部以 `context.Background()` 呼叫 `Watch`。
