# CHANGELOG

## 2026-12-16

- config/provider/file: add `ErrWatchEnded` and `FileProvider.WatchErr() error` to expose why `Watch` ended and distinguish fatal watch termination from non-fatal errors; `WatchErr()` returns `nil` before `Done()` closes and when stopped by `stop()` or context cancellation (including when `stop()` wins the cancel check before reporting), and returns the `ErrWatchEnded`-wrapped error written before `Done()` closes on fatal termination (link directory removal as `config: watch ended: watch directory removed: <dir>`, non-overflow watcher errors preserving the underlying error via `%w`, and — as an explicit extension to error reporting timing — unexpected `Events()`/`Errors()` channel closure while `ctx` is uncanceled as `config: watch ended: watcher closed`, reported once via `OnError`/`Logger`); non-fatal errors (reload decode/read errors, temporary symlink resolution errors, separate target directory removal, `fsnotify.ErrEventOverflow`, and target directory `Add` failures) continue watching without wrapping `ErrWatchEnded`

- config/provider/file: add `FileProvider.DecodeStrict(target any) error` and `ErrNotLoaded` to strictly decode the last successfully loaded raw content via `go.yaml.in/yaml/v4` `Decoder` with `KnownFields(true)` (supports YAML/JSON, `yaml` tags, `,inline`, custom `UnmarshalYAML` outside `rwMutex`, and `*yaml.Node`; returns `nil` without modifying `target` on `io.EOF`/empty content; returns `ErrNotLoaded` before first successful load and an error when `target` is not a non-nil pointer), safe alongside `Watch` without changing `Scan`/`ScanStrict`/`Get`/`Content`
- config: add `AddChangeListener(fn ChangedEvent) func()` supporting multiple coexisting change listeners in registration order per provider (alongside `OnChangedEvent`) with per-listener idempotent non-blocking `remove` (`time.Timer.Stop`/`context.AfterFunc` semantics per provider forwarding goroutine: at most one invocation per provider that already passed the locked cancel check before `remove` returns can still run to completion; `nil` returns a no-op)
- config/provider/file: follow symlink targets in `Watch` via `filepath.EvalSymlinks` (watching both link directory and target directory when distinct, matching resolved target filename only when the resolved target actually resides in the link directory or active target directory, updating target path/watch state only after `Add` succeeds and retrying on failure, and marking a removed separate target directory unwatched and reporting once without stopping so later link `Create`/`Rename`/`Remove`/`..data` events or overflow re-watch it); report temporary symlink resolution failures once immediately only when the watched path starts as a symlink (regular files keep debounced read errors); recover from `fsnotify.ErrEventOverflow` by reporting once, re-resolving symlink (reporting failures without scheduling reload), scheduling reload on success, and continuing to watch

- config: change `AddProviderWithContext` to return `(stop, done)` (panics on nil ctx) and add `WaitProviders(ctx)` and `ScanStrict` (rejecting unknown keys); make `stop` and `RemoveAllPrividers` cancel immediately without waiting (preventing recursion or mutual-callback deadlocks) with locked pre-callback cancel checks (`time.Timer.Stop`/`context.AfterFunc` semantics: at most one callback that already passed the check before `stop` returns can still execute; wait on `done` or `WaitProviders` to confirm exit); `AddProviderWithContext` `stop` also stops forwarding events already sent to `Configuration`; guard `changedEvent` and provider slices with locking; return `mapstructure.NewDecoder` errors in `Scan`/`ScanStrict`
- config/provider/file: upgrade YAML parser from `gopkg.in/yaml.v3` to `go.yaml.in/yaml/v4` `v4.0.0`; add stoppable `Watch(ctx, WatchOptions)` and `Done() <-chan struct{}` (rejects nil ctx; `Done()` closes only after a successfully started `Watch` exits; pins initial resolved `AddPath` target) watching parent directories (in-place writes, atomic renames, editor renames, `..data` symlink swaps, file delete/restore, and clean shutdown on directory removal or watcher error) with non-blocking `stop` (stops new events only; does not block events already sent into `NotifyChange()`), locked `OnError`/`Logger` cancel gating (at most one already-checked invocation can still run after `stop`), configurable trailing debounce (default 2s), and `slog.Logger`/`OnError` reporting without standard `log`; replace `cache`, `content`, and hash atomically on valid decode; treat unchanged content as a no-op (`nil`, no event)
- lint: upgrade `.golangci.yml`, `.github/workflows/build.yml`, and `Makefile` `docker_lint` to `golangci-lint` v2 (`v2.13`), excluding v2-added rules not enabled by the v1.59 config (`gosec` `G115`/`G124`, `staticcheck` `ST1012`/`QF1012`)

## 2026-03-30

- cache/v2: LRU cache supports generic key type

## 2024-09-30

- cache/v2: use nano for expiration

## 2023-12-09

- connpool: add new connection pool package

## 2023-12-02

- request: add `EndCtx` function which allow user to pass context with deadline

## 2023-06-23

- log: redesign log package v3

## 2023-04-15

- config: redesign `OnChangedEvent` function

## 2023-04-12

- config: add `IntSlice`, `StringSlice`, `Float64Slice` functions

## 2023-04-08

- config: add `StringMap` and `StringMapString` functions
- [breaking] request: rename `Set` to `Header` function

## 2023-03-16

- cache: add generic cache v2

## 2022-09-18

- log: improve log console color output

## 2022-09-04

- config: `config.scan` supports string to `time.Duration`

## 2022-06-15

- log: rename `log.Inferface` to `log.Any`

## 2021-06-26

- config: new design for config package
