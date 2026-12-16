package file

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nite-coder/blackbear/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

// convert: https://onlineyamltools.com/convert-yaml-to-json

var (
	yamlContent = `
env: "test"
app:
  id: blackbear

logs:
  - name: clog
    type: console
    min_level: debug
  - name: graylog
    type: gelf
    min_level: debug

datasource:
  - name1
  - name2
  - name3

web:
  port: 10080
  ping: true
`

	newYamlContent = `
env: "test1"
app:
  id: blackbear1
`

	jsonContent = `
{
	"env": "test",
	"app": {
		"id": "blackbear"
	},
	"logs": [
		{
		"name": "clog",
		"type": "console",
		"min_level": "debug"
		},
		{
		"name": "graylog",
		"type": "gelf",
		"min_level": "debug"
		}
	],
	"datasource": [
		"name1",
		"name2",
		"name3"
	],
	"web": {
		"port": 10080,
		"ping": true
	}
}
`
)

func TestConfig(t *testing.T) {
	tests := []struct {
		format  ConfigType
		content string
	}{
		{
			ConfigTypeYAML,
			yamlContent,
		},
		{
			ConfigTypeJSON,
			jsonContent,
		},
	}

	for _, test := range tests {
		fileProvder := New()
		fileProvder.SetConfigType(test.format)
		err := fileProvder.LoadContent(test.content)
		require.NoError(t, err)

		val, err := fileProvder.Get("env")
		require.NoError(t, err)
		require.Equal(t, "test", val)

		val, err = fileProvder.Get("app.id")
		require.NoError(t, err)
		require.Equal(t, "blackbear", val)

		_, err = fileProvder.Get("hello")
		require.ErrorIs(t, config.ErrKeyNotFound, err)

		val, err = fileProvder.Get("datasource.2")
		assert.NoError(t, err)
		assert.Equal(t, "name3", val)

		_, err = fileProvder.Get("datasource.4")
		assert.ErrorIs(t, config.ErrKeyNotFound, err)

		val, err = fileProvder.Get("logs.1.name")
		assert.NoError(t, err)
		assert.Equal(t, "graylog", val)

	}
}

func TestLoadPathOrder(t *testing.T) {
	fileProvder := New()
	err := fileProvder.Load()
	assert.True(t, errors.Is(err, config.ErrFileNotFound))
}

func TestWatchConfig(t *testing.T) {
	t.Cleanup(config.RemoveAllPrividers)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte(yamlContent), 0o600))

	fileProvider := New()
	fileProvider.AddPath(dir)
	require.NoError(t, fileProvider.Load())

	var count atomic.Int64
	changed := make(chan struct{}, 2)
	config.OnChangedEvent(func() error {
		count.Add(1)
		changed <- struct{}{}
		return nil
	})
	config.AddProvider(fileProvider)

	stop, err := fileProvider.Watch(context.Background(), WatchOptions{
		Debounce: 20 * time.Millisecond,
	})
	require.NoError(t, err)
	t.Cleanup(stop)

	val, err := config.String("env")
	require.NoError(t, err)
	require.Equal(t, "test", val)

	require.NoError(t, os.WriteFile(path, []byte(newYamlContent), 0o600))

	select {
	case <-changed:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for change event")
	}

	assert.Equal(t, int64(1), count.Load())
	val, err = config.String("env")
	require.NoError(t, err)
	assert.Equal(t, "test1", val)
}

func TestLoad_RemovedKeyIsDeleted(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\nold: x\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))
	require.NoError(t, p.Load())

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)

	_, err = p.Get("old")
	require.ErrorIs(t, err, config.ErrKeyNotFound)
}

func TestLoad_InvalidContentPreservesState(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	valid := "a: 2\n"
	require.NoError(t, os.WriteFile(path, []byte(valid), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	require.NoError(t, os.WriteFile(path, []byte("a: 3\nb: [unclosed\n"), 0o600))
	err := p.Load()
	require.Error(t, err)

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	assert.Equal(t, valid, p.Content())
}

func TestLoad_SameContentReturnsNil(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())
	require.NoError(t, p.Load())
}

func setupWatchedConfig(t *testing.T, dir string, initial string, opts WatchOptions) (*FileProvider, <-chan struct{}, *atomic.Int64, func()) {
	t.Helper()

	t.Cleanup(config.RemoveAllPrividers)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	var count atomic.Int64
	changed := make(chan struct{}, 8)
	config.OnChangedEvent(func() error {
		count.Add(1)
		changed <- struct{}{}
		return nil
	})
	stopAdd := config.AddProviderWithContext(context.Background(), p)

	stopWatch, err := p.Watch(context.Background(), opts)
	require.NoError(t, err)

	stop := func() {
		stopWatch()
		stopAdd()
	}
	t.Cleanup(stop)

	_ = initial
	return p, changed, &count, stop
}

func waitForEvent(t *testing.T, ch <-chan struct{}) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for change event")
	}
}

func TestWatch_StopAndContextCancel(t *testing.T) {
	defer goleak.VerifyNone(t)

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	t.Cleanup(config.RemoveAllPrividers)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	var count atomic.Int64
	changed := make(chan struct{}, 4)
	config.OnChangedEvent(func() error {
		count.Add(1)
		changed <- struct{}{}
		return nil
	})

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	ctx, cancel := context.WithCancel(context.Background())
	stopAdd := config.AddProviderWithContext(ctx, p)
	stopWatch, err := p.Watch(ctx, WatchOptions{Debounce: 20 * time.Millisecond})
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))
	waitForEvent(t, changed)
	assert.Equal(t, int64(1), count.Load())

	cancel()
	stopWatch()
	select {
	case _, ok := <-p.NotifyChange():
		require.False(t, ok)
	default:
		t.Fatal("watcher event channel was not closed before stop returned")
	}
	stopAdd()

	require.NoError(t, os.WriteFile(path, []byte("a: 3\n"), 0o600))
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)
}

func TestWatch_SetupErrorsReturnError(t *testing.T) {
	t.Parallel()

	p := New()
	p.AddPath(t.TempDir())

	stop, err := p.Watch(context.Background(), WatchOptions{Debounce: 20 * time.Millisecond})
	require.Error(t, err)
	assert.Nil(t, stop)
	require.ErrorIs(t, err, config.ErrFileNotFound)
}

func TestWatchConfig_LegacyCompat(t *testing.T) {
	missing := New()
	missing.AddPath(t.TempDir())
	err := missing.WatchConfig()
	require.ErrorIs(t, err, config.ErrFileNotFound)

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())
	require.NoError(t, p.WatchConfig())
	t.Cleanup(p.stop)
}

func TestWatch_RuntimeErrorsReportedViaLoggerAndCallback(t *testing.T) {
	var stdLogBuf bytes.Buffer
	origWriter := log.Default().Writer()
	log.SetOutput(&stdLogBuf)
	t.Cleanup(func() {
		log.SetOutput(origWriter)
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	valid := "a: 1\n"
	require.NoError(t, os.WriteFile(path, []byte(valid), 0o600))

	var slogBuf bytes.Buffer
	var slogMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(&syncBuffer{mu: &slogMu, buf: &slogBuf}, nil))

	errCh := make(chan error, 4)
	p, changed, count, _ := setupWatchedConfig(t, dir, valid, WatchOptions{
		Debounce: 20 * time.Millisecond,
		Logger:   logger,
		OnError: func(err error) {
			errCh <- err
		},
	})

	require.NoError(t, os.WriteFile(path, []byte("a: [broken\n"), 0o600))

	select {
	case err := <-errCh:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watch error callback")
	}

	assert.Equal(t, int64(0), count.Load())
	select {
	case <-changed:
		t.Fatal("unexpected change event on invalid YAML")
	default:
	}

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 1, val)
	assert.Equal(t, valid, p.Content())

	slogMu.Lock()
	logged := slogBuf.String()
	slogMu.Unlock()
	assert.NotEmpty(t, logged)
	assert.Empty(t, stdLogBuf.String())
}

type syncBuffer struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func TestWatch_InPlaceWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p, changed, count, _ := setupWatchedConfig(t, dir, "a: 1\n", WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	require.NoError(t, os.WriteFile(filepath.Join(dir, "unrelated.yml"), []byte("x: 9\n"), 0o600))
	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))

	waitForEvent(t, changed)
	assert.Equal(t, int64(1), count.Load())
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
}

func TestWatch_AtomicTempRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p, changed, count, _ := setupWatchedConfig(t, dir, "a: 1\n", WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	tmpPath := filepath.Join(dir, "app.yml.tmp")
	require.NoError(t, os.WriteFile(tmpPath, []byte("a: 2\n"), 0o600))
	require.NoError(t, os.Rename(tmpPath, path))

	waitForEvent(t, changed)
	assert.Equal(t, int64(1), count.Load())
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
}

func TestWatch_EditorBackupRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p, changed, count, _ := setupWatchedConfig(t, dir, "a: 1\n", WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	backup := filepath.Join(dir, "app.yml~")
	tmpPath := filepath.Join(dir, "app.yml.new")
	require.NoError(t, os.WriteFile(tmpPath, []byte("a: 2\n"), 0o600))
	require.NoError(t, os.Rename(path, backup))
	require.NoError(t, os.Rename(tmpPath, path))
	require.NoError(t, os.Remove(backup))

	waitForEvent(t, changed)
	assert.Equal(t, int64(1), count.Load())
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
}

func TestWatch_SymlinkDataSwap(t *testing.T) {
	dir := t.TempDir()
	v1Dir := filepath.Join(dir, "..v1")
	require.NoError(t, os.MkdirAll(v1Dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(v1Dir, "app.yml"), []byte("a: 1\n"), 0o600))

	dataLink := filepath.Join(dir, "..data")
	require.NoError(t, os.Symlink("..v1", dataLink))
	require.NoError(t, os.Symlink(filepath.Join("..data", "app.yml"), filepath.Join(dir, "app.yml")))

	p, changed, count, _ := setupWatchedConfig(t, dir, "a: 1\n", WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	v2Dir := filepath.Join(dir, "..v2")
	require.NoError(t, os.MkdirAll(v2Dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(v2Dir, "app.yml"), []byte("a: 2\n"), 0o600))

	tmpLink := filepath.Join(dir, "..data_tmp")
	require.NoError(t, os.Symlink("..v2", tmpLink))
	require.NoError(t, os.Rename(tmpLink, dataLink))

	waitForEvent(t, changed)
	assert.Equal(t, int64(1), count.Load())
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
}

func TestWatch_TrailingDebounceCoalescesBurst(t *testing.T) {
	assert.Equal(t, 2*time.Second, DefaultWatchDebounce)

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p, changed, count, _ := setupWatchedConfig(t, dir, "a: 1\n", WatchOptions{
		Debounce: 60 * time.Millisecond,
	})

	for _, body := range []string{"a: 2\n", "a: 3\n", "a: 4\n", "a: 5\n", "a: 6\n"} {
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}

	waitForEvent(t, changed)
	assert.Equal(t, int64(1), count.Load())

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 6, val)

	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 120*time.Millisecond, 10*time.Millisecond)
}

func TestWatch_InvalidContentThenRecover(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	errCh := make(chan error, 4)
	p, changed, count, _ := setupWatchedConfig(t, dir, "a: 1\n", WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(err error) {
			errCh <- err
		},
	})

	require.NoError(t, os.WriteFile(path, []byte("a: [broken\n"), 0o600))
	select {
	case err := <-errCh:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for error callback")
	}

	assert.Equal(t, int64(0), count.Load())
	assert.Equal(t, "a: 1\n", p.Content())

	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))
	waitForEvent(t, changed)
	assert.Equal(t, int64(1), count.Load())

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
}

func TestWatch_SameContentEmitsNoEventOrError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	var errCount atomic.Int64
	p, changed, count, _ := setupWatchedConfig(t, dir, "a: 1\n", WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(error) {
			errCount.Add(1)
		},
	})

	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))
	assert.Never(t, func() bool {
		return count.Load() > 0 || errCount.Load() > 0
	}, 80*time.Millisecond, 5*time.Millisecond)

	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))
	waitForEvent(t, changed)
	assert.Equal(t, int64(1), count.Load())
	assert.Equal(t, int64(0), errCount.Load())

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
}

func TestWatch_LoadAfterStopDoesNotPanic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	stop, err := p.Watch(context.Background(), WatchOptions{Debounce: 20 * time.Millisecond})
	require.NoError(t, err)
	stop()

	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))
	require.NoError(t, p.Load())
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)

	require.NoError(t, p.LoadContent("a: 3\n"))
	val, err = p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 3, val)
}

func TestWatch_StopDoesNotBlockWithoutNotifyReader(t *testing.T) {
	defer goleak.VerifyNone(t)

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	stop, err := p.Watch(context.Background(), WatchOptions{Debounce: 15 * time.Millisecond})
	require.NoError(t, err)
	t.Cleanup(stop)

	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))
	require.Eventually(t, func() bool {
		val, getErr := p.Get("a")
		return getErr == nil && val == 2
	}, 2*time.Second, 5*time.Millisecond)

	require.NoError(t, os.WriteFile(path, []byte("a: 3\n"), 0o600))
	require.Eventually(t, func() bool {
		val, getErr := p.Get("a")
		return getErr == nil && val == 3
	}, 2*time.Second, 5*time.Millisecond)

	stop()
	select {
	case v, ok := <-p.NotifyChange():
		if ok {
			_, closedOk := <-p.NotifyChange()
			require.False(t, closedOk)
			_ = v
		}
	default:
		t.Fatal("watcher event channel was not closed before stop returned")
	}
}

func TestWatch_SecondCallReturnsError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	stop, err := p.Watch(context.Background(), WatchOptions{Debounce: 20 * time.Millisecond})
	require.NoError(t, err)

	secondStop, secondErr := p.Watch(context.Background(), WatchOptions{Debounce: 20 * time.Millisecond})
	require.Error(t, secondErr)
	assert.Nil(t, secondStop)

	stop()

	thirdStop, thirdErr := p.Watch(context.Background(), WatchOptions{Debounce: 20 * time.Millisecond})
	require.Error(t, thirdErr)
	assert.Nil(t, thirdStop)
}

func TestFileProvider_ConcurrentLoadAndRead(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\nold: x\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	stopCh := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		contents := []string{"a: 2\n", "a: [broken\n", "a: 3\nold: y\n"}
		for i := 0; ; i++ {
			select {
			case <-stopCh:
				return
			default:
				_ = p.LoadContent(contents[i%len(contents)])
				_ = p.Load()
			}
		}
	}()

	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					_, _ = p.Get("a")
					_, _ = p.Get("old")
					_ = p.Content()
				}
			}
		}()
	}

	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	<-timer.C
	close(stopCh)
	wg.Wait()
}
