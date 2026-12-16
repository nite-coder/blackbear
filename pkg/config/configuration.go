package config

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/mitchellh/mapstructure"
	"github.com/nite-coder/blackbear/pkg/cast"
)

var (
	cfg                     = new()
	ErrFileNotFound         = errors.New("config: config file was not found")
	ErrKeyNotFound          = errors.New("config: key was not found")
	ErrProviderNotFound     = errors.New("config: no provider is added to config.  Provider need to be added first")
	ErrConfigTypeNotSupport = errors.New("config: type is not support")
)

type ChangedEvent func() error

type changeListener struct {
	fn      ChangedEvent
	removed bool
}

type providerEntry struct {
	cbMu     sync.Mutex
	cancel   context.CancelFunc
	done     chan struct{}
	stopOnce sync.Once
}

func (e *providerEntry) stop() {
	e.stopOnce.Do(func() {
		e.cbMu.Lock()
		e.cancel()
		e.cbMu.Unlock()
	})
}

func (e *providerEntry) forward(ctx context.Context, ch <-chan bool) {
	defer close(e.done)

	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ch:
			if !ok {
				return
			}
			e.cbMu.Lock()
			if ctx.Err() != nil {
				e.cbMu.Unlock()
				return
			}
			cfg.rwMutex.RLock()
			fn := cfg.changedEvent
			listeners := append([]*changeListener(nil), cfg.listeners...)
			cfg.rwMutex.RUnlock()
			e.cbMu.Unlock()

			if fn != nil {
				_ = fn()
			}

			for _, l := range listeners {
				e.cbMu.Lock()
				if ctx.Err() != nil {
					e.cbMu.Unlock()
					return
				}
				cfg.rwMutex.RLock()
				removed := l.removed
				listenerFn := l.fn
				cfg.rwMutex.RUnlock()
				e.cbMu.Unlock()

				if !removed && listenerFn != nil {
					_ = listenerFn()
				}
			}
		}
	}
}

type Configuration struct {
	providers    []Provider
	entries      []*providerEntry
	stopping     []*providerEntry
	rwMutex      sync.RWMutex
	changedEvent ChangedEvent
	listeners    []*changeListener
}

func new() *Configuration {
	c := &Configuration{
		providers: []Provider{},
	}

	return c
}

// OnChangedEvent registers a callback invoked when any provider notifies a config change.
func OnChangedEvent(event ChangedEvent) {
	cfg.rwMutex.Lock()
	cfg.changedEvent = event
	cfg.rwMutex.Unlock()
}

// AddChangeListener registers a callback invoked in registration order per provider forwarding
// goroutine whenever that provider notifies a config change, and returns a function that removes
// only this listener. Each registered provider forwards notifications independently, so
// registration-order sequential execution and the locked cancellation check (time.Timer.Stop /
// context.AfterFunc semantics: no new invocation passes the check after remove returns, and at
// most one already-checked invocation per provider forwarding goroutine can run to completion)
// apply per provider. Calling remove is safe from any goroutine (including inside a listener)
// and idempotent; it cancels without waiting. Passing nil returns a no-op remove function.
func AddChangeListener(event ChangedEvent) func() {
	if event == nil {
		return func() {}
	}

	listener := &changeListener{fn: event}
	cfg.rwMutex.Lock()
	cfg.listeners = append(cfg.listeners, listener)
	cfg.rwMutex.Unlock()

	var removeOnce sync.Once
	return func() {
		removeOnce.Do(func() {
			cfg.rwMutex.Lock()
			listener.removed = true
			for i, item := range cfg.listeners {
				if item == listener {
					cfg.listeners = slices.Delete(cfg.listeners, i, i+1)
					break
				}
			}
			cfg.rwMutex.Unlock()
		})
	}
}

// AddProvider registers a provider for config lookups and change notifications.
func AddProvider(provider Provider) {
	AddProviderWithContext(context.Background(), provider)
}

// AddProviderWithContext registers a provider and forwards its NotifyChange events until ctx is
// canceled, the provider channel closes, or the returned stop function is called.
// The returned stop function cancels forwarding immediately without waiting; done is closed once
// the forwarding goroutine has exited. Passing a nil ctx panics.
func AddProviderWithContext(ctx context.Context, provider Provider) (func(), <-chan struct{}) {
	if ctx == nil {
		panic("config: nil context")
	}

	stopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	entry := &providerEntry{
		cancel: cancel,
		done:   done,
	}

	cfg.rwMutex.Lock()
	next := make([]Provider, len(cfg.providers)+1)
	copy(next, cfg.providers)
	next[len(cfg.providers)] = provider
	cfg.providers = next
	cfg.entries = append(cfg.entries, entry)
	cfg.rwMutex.Unlock()

	if ch := provider.NotifyChange(); ch != nil {
		go entry.forward(stopCtx, ch)
	} else {
		close(done)
	}

	return entry.stop, done
}

func pruneStoppedEntries(entries []*providerEntry) []*providerEntry {
	var alive []*providerEntry
	for _, e := range entries {
		select {
		case <-e.done:
		default:
			alive = append(alive, e)
		}
	}
	return alive
}

// RemoveAllPrividers clears all registered providers and cancels their forwarding goroutines
// without waiting. Call WaitProviders outside any callback to wait for them to exit.
func RemoveAllPrividers() {
	cfg.rwMutex.Lock()
	entries := cfg.entries
	cfg.providers = []Provider{}
	cfg.entries = nil
	alive := pruneStoppedEntries(cfg.stopping)
	alive = append(alive, entries...)
	cfg.stopping = alive
	cfg.rwMutex.Unlock()

	for _, e := range entries {
		e.stop()
	}
}

// WaitProviders waits until all provider forwarding goroutines registered prior to this call
// have exited, or until ctx is canceled. Passing a nil ctx returns an error.
func WaitProviders(ctx context.Context) error {
	if ctx == nil {
		return errors.New("config: nil context")
	}

	cfg.rwMutex.Lock()
	pending := make([]*providerEntry, 0, len(cfg.entries)+len(cfg.stopping))
	pending = append(pending, cfg.entries...)
	pending = append(pending, cfg.stopping...)
	cfg.rwMutex.Unlock()

	for _, e := range pending {
		select {
		case <-e.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	cfg.rwMutex.Lock()
	cfg.stopping = pruneStoppedEntries(cfg.stopping)
	cfg.rwMutex.Unlock()

	return nil
}

func providersSnapshot() []Provider {
	cfg.rwMutex.RLock()
	providers := cfg.providers
	cfg.rwMutex.RUnlock()
	return providers
}

// String returns a string type value which has the key.
func String(key string, defaultValue ...string) (string, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToString(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return "", fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// StringMap returns a map[string]interface{} type value which has the key.
func StringMap(key string, defaultValue ...map[string]interface{}) (map[string]interface{}, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToStringMap(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return nil, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// StringMapString returns a map[string]string type value which has the key.
func StringMapString(key string, defaultValue ...map[string]string) (map[string]string, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToStringMapString(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return nil, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// Int returns a int type value which has the key.
func Int(key string, defaultValue ...int) (int, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToInt(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return 0, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// Int32 returns a int32 type value which has the key.
func Int32(key string, defaultValue ...int32) (int32, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToInt32(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return 0, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// Int64 returns a int64 type value which has the key.
func Int64(key string, defaultValue ...int64) (int64, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToInt64(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return 0, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// Float32 returns a float32 type value which has the key.
func Float32(key string, defaultValue ...float32) (float32, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToFloat32(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return 0, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// Float64 returns a float64 type value which has the key.
func Float64(key string, defaultValue ...float64) (float64, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToFloat64(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return 0, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// Bool returns a boolean type value which has the key.
func Bool(key string, defaultValue ...bool) (bool, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToBool(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return false, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// StringSlice returns the value associated with the key as a slice of strings.
func StringSlice(key string, defaultValue ...[]string) ([]string, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToStringSlice(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return []string{}, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// IntSlice returns the value associated with the key as a slice of int.
func IntSlice(key string, defaultValue ...[]int) ([]int, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToIntSlice(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return []int{}, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// Float64Slice returns the value associated with the key as a slice of float.
func Float64Slice(key string, defaultValue ...[]float64) ([]float64, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToFloat64Slice(val)
	}

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return []float64{}, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// Duration returns a time.Duration value which has the key.
func Duration(key string, defaultValue ...time.Duration) (time.Duration, error) {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)

		if err != nil {
			continue
		}

		return cast.ToDuration(val)
	}

	var d time.Duration

	if len(defaultValue) > 0 {
		return defaultValue[0], nil
	}

	return d, fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}

// Scan binds a value which has the key.
func Scan(key string, value interface{}) error {
	return scan(key, value, false)
}

// ScanStrict binds a value which has the key and returns an error if unknown keys are present.
func ScanStrict(key string, value interface{}) error {
	return scan(key, value, true)
}

func scan(key string, value interface{}, errorUnused bool) error {
	for _, p := range providersSnapshot() {
		val, err := p.Get(key)
		if err != nil {
			continue
		}

		decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
			DecodeHook:       mapstructure.StringToTimeDurationHookFunc(),
			WeaklyTypedInput: true,
			ErrorUnused:      errorUnused,
			Result:           value,
		})
		if err != nil {
			return err
		}

		if err = decoder.Decode(val); err != nil {
			return err
		}
		return nil
	}

	return fmt.Errorf("%w, key: %s", ErrKeyNotFound, key)
}
