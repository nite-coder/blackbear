# 配置管理

## 介紹
用來管理系統配置，目前支援 `環境變數`, `文件檔案` 等模組，執行順序依照加入模組的先後。

* 環境變數: 讀取環境變數
* 文件檔案: 讀取檔案內容與監看變更，支援 `YAML`, `JSON` 等格式

## 使用方式

範例配置文件 (`app.yml`)
```yml
app:
  id: blackbear
web:
  port: 10080
  ping: true
```

1. 設定 `文件檔案` 模組與讀取配置內容
```go
fileProvider := file.New()
fileProvider.SetConfigName("config.yml") // 手動修改為讀取 config.yml，預設讀取 app.yml
fileProvider.SetConfigType("yaml")       // 若檔案無副檔名可指定 yaml 或 json
if err := fileProvider.Load(); err != nil {
    return err
}

stopAdd, addDone := config.AddProviderWithContext(ctx, fileProvider) // ctx 不可為 nil，否則 panic
defer func() {
    stopAdd()
    <-addDone
}()

appID, err := config.String("app.id")
port, err := config.Int32("web.port", 10080)
```

2. 結構綁定（`Scan` 與 `ScanStrict`）
```go
type WebConfig struct {
    Port int  `mapstructure:"port"`
    Ping bool `mapstructure:"ping"`
}

var web WebConfig
err := config.Scan("web", &web)       // 忽略未知鍵
err = config.ScanStrict("web", &web) // 若設定檔出現未定義的鍵則回傳錯誤
```

若需要保留 `yaml` tag、`,inline`、自訂 `UnmarshalYAML`、嚴格型別檢查（不進行弱型別轉換）與 YAML 行號，或需以 `*yaml.Node` 檢查原始節點樹，可直接對獨立的 `file.FileProvider` 呼叫 `DecodeStrict`（不經全域 `config`，也不影響既有的 `Scan`／`ScanStrict`）：
```go
type AppConfig struct {
	Web WebYAML `yaml:"web"`
}

var app AppConfig
err := fileProvider.DecodeStrict(&app) // 使用 go.yaml.in/yaml/v4 Decoder + KnownFields(true)
```

3. 監看檔案變更並可停止
```go
removeListener := config.AddChangeListener(func() error {
    // 每次成功重讀後至少再執行一次；監聽者應只送訊號、不做長工作，
    // 因同一次事件會依登記順序呼叫所有監聽者，執行很久會延後排在後面的監聽者。
    return nil
})
defer removeListener()

stopWatch, err := fileProvider.Watch(ctx, file.WatchOptions{ // ctx 不可為 nil，否則回傳錯誤
    Debounce: 2 * time.Second, // 預設值為 file.DefaultWatchDebounce (2s)
    Logger:   slog.Default(),
    OnError: func(err error) {
        if errors.Is(err, file.ErrWatchEnded) {
            /* 監看已致命結束 */
            return
        }
        /* 重讀失敗、暫時斷鏈或 overflow 等非致命錯誤，監看仍繼續 */
    },
})
if err != nil {
    return err
}
defer func() {
    stopWatch()
    <-fileProvider.Done()
    if watchErr := fileProvider.WatchErr(); watchErr != nil {
        /* 監看因致命事件結束之原因 */
    }
}()
```

- `config.AddChangeListener(fn)` 可在同一行程登記多個變更監聽者，並回傳只取消該監聽者的 `remove()`（傳入 `nil` 回傳 no-op）。`remove()` 具冪等性、可在任何 goroutine（含回呼內）呼叫且不等待；其取消語意與 `time.Timer.Stop`、`context.AfterFunc` 相同，若某次呼叫已在 `remove()` 返回前通過鎖內尚未取消的檢查，該次仍會在返回後執行完，返回後不會再有新呼叫通過該檢查。每個已加入的 provider 各自獨立轉送變更事件，因此「依登記順序」、「循序呼叫」以及「`remove()` 返回前至多一次已通過檢查的執行」皆是針對**同一個 provider 轉送 goroutine** 而言（多個 provider 時不會跨 provider 序列化）。同一個 provider 的每次事件會依登記順序呼叫當下所有監聽者，單一監聽者回傳錯誤（照舊丟棄）不影響後續監聽者；一個監聽者執行很久會延後排在後面的監聽者，故監聽者應只送訊號、不做長工作。`config.OnChangedEvent(fn)` 仍保留相容性，可與 `AddChangeListener` 並存。
- `stopWatch()`、`stopAdd()` 與 `RemoveAllPrividers()` 只取消而不等待，在任何 goroutine（包括變更回呼或 `OnError` 回呼內，或多個 provider 互相停止）呼叫皆立即返回；回呼在鎖內通過「尚未取消」檢查後才釋放鎖並執行。若某次回呼已在 `stop` 返回前通過鎖內檢查（每個監看或轉送實例至多一次），即使已於鎖後釋放鎖且尚未進入回呼函式，該次仍會執行，語意與 `time.Timer.Stop`、`context.AfterFunc` 相同；要確定回呼已完全結束，請在回呼之外等待完成訊號。
- `stopWatch()` 只停止產生新的檔案變更事件與 `OnError` 回呼，不會擋住已送進 `NotifyChange()` channel 的事件；已送進 `Configuration` 的事件由 `AddProviderWithContext` 回傳的 `stopAdd()`（或 `RemoveAllPrividers()`）停止轉送。
- 若要在回呼之外等待背景 goroutine 完全退出，可等待 `fileProvider.Done()`（僅在 `Watch` 成功啟動的監看結束後關閉；未呼叫 `Watch` 或 `Watch` 失敗回傳錯誤時不會關閉）、`AddProviderWithContext` 回傳的 `done` channel，或呼叫 `config.WaitProviders(ctx)`。等待 `fileProvider.Done()` 關閉後可呼叫 `fileProvider.WatchErr()` 取得結束原因：`Done()` 關閉前一律回傳 `nil`，因 `stop()` 或取消 `ctx` 結束亦為 `nil`，因致命事件（連結目錄被刪、非溢出 watcher 錯誤或 `ctx` 未取消下通道意外關閉）結束則回傳包裝了 `file.ErrWatchEnded` 的錯誤（與 `OnError` 收到的為同一錯誤；非致命錯誤不包裝 `file.ErrWatchEnded`）。

## 更新檢查
`file.FileProvider` 採用快取與內容雜湊機制：內容相同時重讀不回傳錯誤也不觸發變更通知；僅在解碼成功時原子替換整份設定與原始內容。
