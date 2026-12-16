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

3. 監看檔案變更並可停止
```go
config.OnChangedEvent(func() error {
    // 每次成功重讀後至少再執行一次；執行中若連續重讀可合併為一次，讀取當下最新設定
    return nil
})

stopWatch, err := fileProvider.Watch(ctx, file.WatchOptions{ // ctx 不可為 nil，否則回傳錯誤
    Debounce: 2 * time.Second, // 預設值為 file.DefaultWatchDebounce (2s)
    Logger:   slog.Default(),
    OnError:  func(err error) { /* 處理重讀或監看錯誤 */ },
})
if err != nil {
    return err
}
defer func() {
    stopWatch()
    <-fileProvider.Done()
}()
```

- `stopWatch()`、`stopAdd()` 與 `RemoveAllPrividers()` 只取消而不等待，在任何 goroutine（包括變更回呼或 `OnError` 回呼內，或多個 provider 互相停止）呼叫皆立即返回；回呼在鎖內通過「尚未取消」檢查後才釋放鎖並執行。若某次回呼已在 `stop` 返回前通過鎖內檢查（每個監看或轉送實例至多一次），即使已於鎖後釋放鎖且尚未進入回呼函式，該次仍會執行，語意與 `time.Timer.Stop`、`context.AfterFunc` 相同；要確定回呼已完全結束，請在回呼之外等待完成訊號。
- `stopWatch()` 只停止產生新的檔案變更事件與 `OnError` 回呼，不會擋住已送進 `NotifyChange()` channel 的事件；已送進 `Configuration` 的事件由 `AddProviderWithContext` 回傳的 `stopAdd()`（或 `RemoveAllPrividers()`）停止轉送。
- 若要在回呼之外等待背景 goroutine 完全退出，可等待 `fileProvider.Done()`（僅在 `Watch` 成功啟動的監看結束後關閉；未呼叫 `Watch` 或 `Watch` 失敗回傳錯誤時不會關閉）、`AddProviderWithContext` 回傳的 `done` channel，或呼叫 `config.WaitProviders(ctx)`。

## 更新檢查
`file.FileProvider` 採用快取與內容雜湊機制：內容相同時重讀不回傳錯誤也不觸發變更通知；僅在解碼成功時原子替換整份設定與原始內容。
