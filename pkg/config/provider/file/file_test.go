package file

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/nite-coder/blackbear/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
	"go.yaml.in/yaml/v4"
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

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for done channel")
	}
}

func cleanupProviders(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		config.RemoveAllPrividers()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = config.WaitProviders(ctx)
	})
}

func TestWatchConfig(t *testing.T) {
	cleanupProviders(t)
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
	t.Cleanup(func() {
		stop()
		waitDone(t, fileProvider.Done())
	})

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
	origHash := p.contentHash

	require.NoError(t, os.WriteFile(path, []byte("a: 3\nb: [unclosed\n"), 0o600))
	err := p.Load()
	require.Error(t, err)

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	assert.Equal(t, valid, p.Content())
	assert.Equal(t, origHash, p.contentHash)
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

func setupWatchedConfig(t *testing.T, dir string, opts WatchOptions) (*FileProvider, <-chan struct{}, *atomic.Int64, func()) {
	t.Helper()

	cleanupProviders(t)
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
	stopAdd, addDone := config.AddProviderWithContext(context.Background(), p)

	stopWatch, err := p.Watch(context.Background(), opts)
	require.NoError(t, err)

	stop := func() {
		stopWatch()
		stopAdd()
	}
	t.Cleanup(func() {
		stop()
		waitDone(t, p.Done())
		waitDone(t, addDone)
	})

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

	cleanupProviders(t)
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
	stopAdd, addDone := config.AddProviderWithContext(ctx, p)
	stopWatch, err := p.Watch(ctx, WatchOptions{Debounce: 20 * time.Millisecond})
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))
	waitForEvent(t, changed)
	assert.Equal(t, int64(1), count.Load())

	cancel()
	stopWatch()
	stopAdd()
	waitDone(t, p.Done())
	waitDone(t, addDone)

	select {
	case _, ok := <-p.NotifyChange():
		require.False(t, ok)
	default:
		t.Fatal("watcher event channel was not closed when Done closed")
	}

	require.NoError(t, os.WriteFile(path, []byte("a: 3\n"), 0o600))
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)
}

func TestWatch_ParentContextCancelStops(t *testing.T) {
	defer goleak.VerifyNone(t)

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	ctx, cancel := context.WithCancel(context.Background())
	_, err := p.Watch(ctx, WatchOptions{Debounce: 20 * time.Millisecond})
	require.NoError(t, err)

	cancel()
	waitDone(t, p.Done())
	select {
	case _, ok := <-p.NotifyChange():
		require.False(t, ok)
	default:
		t.Fatal("NotifyChange was not closed after Done closed")
	}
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

func TestWatch_NilContextReturnsError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	//nolint:staticcheck // verify nil context guard
	stop, err := p.Watch(nil, WatchOptions{Debounce: 20 * time.Millisecond})
	require.Error(t, err)
	assert.Nil(t, stop)
}

func TestWatchConfig_LegacyCompat(t *testing.T) {
	defer goleak.VerifyNone(t)

	missing := New()
	missing.AddPath(t.TempDir())
	err := missing.WatchConfig()
	require.ErrorIs(t, err, config.ErrFileNotFound)

	subDir := filepath.Join(t.TempDir(), "cfg")
	require.NoError(t, os.MkdirAll(subDir, 0o750))
	path := filepath.Join(subDir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(subDir)
	require.NoError(t, p.Load())
	require.NoError(t, p.WatchConfig())

	require.NoError(t, os.RemoveAll(subDir))
	waitDone(t, p.Done())
	select {
	case _, ok := <-p.NotifyChange():
		require.False(t, ok)
	default:
		t.Fatal("NotifyChange was not closed after Done closed")
	}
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
	p, changed, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 20 * time.Millisecond,
		Logger:   logger,
		OnError: func(err error) {
			errCh <- err
		},
	})
	origHash := p.contentHash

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
	assert.Equal(t, origHash, p.contentHash)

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

	p, _, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 25 * time.Millisecond,
	})

	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))

	require.Eventually(t, func() bool {
		val, getErr := p.Get("a")
		return getErr == nil && val == 2 && count.Load() >= 1
	}, 3*time.Second, 5*time.Millisecond)
	assert.Equal(t, int64(1), count.Load())
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)
}

func TestWatch_AtomicTempRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p, _, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	tmpPath := filepath.Join(dir, "app.yml.tmp")
	require.NoError(t, os.WriteFile(tmpPath, []byte("a: 2\n"), 0o600))
	require.NoError(t, os.Rename(tmpPath, path))

	require.Eventually(t, func() bool {
		val, getErr := p.Get("a")
		return getErr == nil && val == 2 && count.Load() == 1
	}, 3*time.Second, 5*time.Millisecond)
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)
}

func TestWatch_EditorBackupRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p, _, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	backup := filepath.Join(dir, "app.yml~")
	tmpPath := filepath.Join(dir, "app.yml.new")
	require.NoError(t, os.WriteFile(tmpPath, []byte("a: 2\n"), 0o600))
	require.NoError(t, os.Rename(path, backup))
	require.NoError(t, os.Rename(tmpPath, path))
	require.NoError(t, os.Remove(backup))

	require.Eventually(t, func() bool {
		val, getErr := p.Get("a")
		return getErr == nil && val == 2 && count.Load() == 1
	}, 3*time.Second, 5*time.Millisecond)
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)
}

func TestWatch_SymlinkDataSwap(t *testing.T) {
	dir := t.TempDir()
	v1Dir := filepath.Join(dir, "..v1")
	require.NoError(t, os.MkdirAll(v1Dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(v1Dir, "app.yml"), []byte("a: 1\n"), 0o600))

	dataLink := filepath.Join(dir, "..data")
	require.NoError(t, os.Symlink("..v1", dataLink))
	require.NoError(t, os.Symlink(filepath.Join("..data", "app.yml"), filepath.Join(dir, "app.yml")))

	p, _, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	v2Dir := filepath.Join(dir, "..v2")
	require.NoError(t, os.MkdirAll(v2Dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(v2Dir, "app.yml"), []byte("a: 2\n"), 0o600))

	tmpLink := filepath.Join(dir, "..data_tmp")
	require.NoError(t, os.Symlink("..v2", tmpLink))
	require.NoError(t, os.Rename(tmpLink, dataLink))

	require.Eventually(t, func() bool {
		val, getErr := p.Get("a")
		return getErr == nil && val == 2 && count.Load() == 1
	}, 3*time.Second, 5*time.Millisecond)
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)
}

func TestWatch_TrailingDebounceCoalescesBurst(t *testing.T) {
	assert.Equal(t, 2*time.Second, DefaultWatchDebounce)

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p, _, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 60 * time.Millisecond,
	})

	for _, body := range []string{"a: 2\n", "a: 3\n", "a: 4\n", "a: 5\n", "a: 6\n"} {
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}

	require.Eventually(t, func() bool {
		val, getErr := p.Get("a")
		return getErr == nil && val == 6 && count.Load() >= 1
	}, 3*time.Second, 5*time.Millisecond)
	assert.Equal(t, int64(1), count.Load())

	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 120*time.Millisecond, 10*time.Millisecond)
}

func TestWatch_InvalidContentThenRecover(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	errCh := make(chan error, 4)
	p, changed, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(err error) {
			errCh <- err
		},
	})
	origHash := p.contentHash

	require.NoError(t, os.WriteFile(path, []byte("a: [broken\n"), 0o600))
	select {
	case err := <-errCh:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for error callback")
	}

	assert.Equal(t, int64(0), count.Load())
	assert.Equal(t, "a: 1\n", p.Content())
	assert.Equal(t, origHash, p.contentHash)

	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))
	waitForEvent(t, changed)
	assert.Equal(t, int64(1), count.Load())

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
}

func TestWatch_SameInvalidContentReportsErrorAgain(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	errCh := make(chan error, 4)
	p, _, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 15 * time.Millisecond,
		OnError: func(err error) {
			errCh <- err
		},
	})
	origHash := p.contentHash

	badYAML := []byte("a: [broken\n")
	require.NoError(t, os.WriteFile(path, badYAML, 0o600))
	select {
	case err := <-errCh:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first error")
	}

	require.NoError(t, os.WriteFile(path, badYAML, 0o600))
	select {
	case err := <-errCh:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for second error on same invalid content")
	}

	assert.Equal(t, int64(0), count.Load())
	assert.Equal(t, "a: 1\n", p.Content())
	assert.Equal(t, origHash, p.contentHash)
}

func TestWatch_SameContentEmitsNoEventOrError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	var errCount atomic.Int64
	p, _, count, _ := setupWatchedConfig(t, dir, WatchOptions{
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
	require.Eventually(t, func() bool {
		val, getErr := p.Get("a")
		return getErr == nil && val == 2 && count.Load() == 1
	}, 3*time.Second, 5*time.Millisecond)
	assert.Equal(t, int64(0), errCount.Load())
}

func TestWatch_DirectoryRemovedStopsWatch(t *testing.T) {
	defer goleak.VerifyNone(t)

	subDir := filepath.Join(t.TempDir(), "watched")
	require.NoError(t, os.MkdirAll(subDir, 0o750))
	path := filepath.Join(subDir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(subDir)
	require.NoError(t, p.Load())

	errCh := make(chan error, 8)
	stop, err := p.Watch(context.Background(), WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(watchErr error) {
			errCh <- watchErr
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		stop()
		waitDone(t, p.Done())
	})

	require.NoError(t, os.RemoveAll(subDir))
	waitDone(t, p.Done())

	select {
	case _, ok := <-p.NotifyChange():
		require.False(t, ok)
	default:
		t.Fatal("NotifyChange was not closed after Done closed")
	}

	var errs []error
	for {
		select {
		case watchErr := <-errCh:
			errs = append(errs, watchErr)
		default:
			require.NotEmpty(t, errs)
			hasDirErr := false
			for _, watchErr := range errs {
				if strings.Contains(watchErr.Error(), "watch directory removed") {
					hasDirErr = true
					break
				}
			}
			assert.True(t, hasDirErr)
			return
		}
	}
}

func TestWatch_FileRemovedThenRestored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	errCh := make(chan error, 4)
	p, changed, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(err error) {
			errCh <- err
		},
	})

	require.NoError(t, os.Remove(path))
	select {
	case err := <-errCh:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for error after file removal")
	}

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 1, val)
	assert.Equal(t, int64(0), count.Load())

	require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))
	waitForEvent(t, changed)
	require.Eventually(t, func() bool {
		v, getErr := p.Get("a")
		return getErr == nil && v == 2
	}, 2*time.Second, 5*time.Millisecond)
	assert.Equal(t, int64(1), count.Load())
}

func TestWatch_FileRenamedAwayThenRestored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	awayPath := filepath.Join(dir, "app.yml.away")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	errCh := make(chan error, 4)
	p, changed, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(err error) {
			errCh <- err
		},
	})

	require.NoError(t, os.Rename(path, awayPath))
	select {
	case err := <-errCh:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for error after rename away")
	}

	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 1, val)
	assert.Equal(t, int64(0), count.Load())

	require.NoError(t, os.WriteFile(awayPath, []byte("a: 2\n"), 0o600))
	require.NoError(t, os.Rename(awayPath, path))
	waitForEvent(t, changed)
	require.Eventually(t, func() bool {
		v, getErr := p.Get("a")
		return getErr == nil && v == 2
	}, 2*time.Second, 5*time.Millisecond)
	assert.Equal(t, int64(1), count.Load())
}

func TestWatch_OnErrorCallsStopDoesNotDeadlock(t *testing.T) {
	defer goleak.VerifyNone(t)

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	stopReturned := make(chan struct{})
	allowReturn := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(allowReturn)
		})
	}
	t.Cleanup(release)

	var stopMu sync.Mutex
	var stopFn func()
	var errCalls atomic.Int64

	stop, err := p.Watch(context.Background(), WatchOptions{
		Debounce: 15 * time.Millisecond,
		OnError: func(error) {
			if errCalls.Add(1) == 1 {
				stopMu.Lock()
				fn := stopFn
				stopMu.Unlock()
				fn()
				close(stopReturned)
				<-allowReturn
			}
		},
	})
	require.NoError(t, err)
	stopMu.Lock()
	stopFn = stop
	stopMu.Unlock()
	t.Cleanup(func() {
		stop()
		release()
		waitDone(t, p.Done())
	})

	require.NoError(t, os.WriteFile(path, []byte("a: [broken\n"), 0o600))

	select {
	case <-stopReturned:
	case <-time.After(3 * time.Second):
		release()
		t.Fatal("stop inside OnError deadlocked")
	}

	release()
	waitDone(t, p.Done())

	require.NoError(t, os.WriteFile(path, []byte("a: [still-broken\n"), 0o600))
	assert.Never(t, func() bool {
		return errCalls.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)
}

func recurseFileFrames(depth int, fn func()) int {
	if depth <= 0 {
		fn()
		return 1
	}
	return recurseFileFrames(depth-1, fn) + 1
}

func TestWatch_OnErrorCallsStopAfterDeepRecursion(t *testing.T) {
	defer goleak.VerifyNone(t)

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	stopReturned := make(chan struct{})
	allowReturn := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(allowReturn)
		})
	}
	t.Cleanup(release)

	var stopMu sync.Mutex
	var stopFn func()
	var errCalls atomic.Int64

	stop, err := p.Watch(context.Background(), WatchOptions{
		Debounce: 15 * time.Millisecond,
		OnError: func(error) {
			if errCalls.Add(1) == 1 {
				recurseFileFrames(100, func() {
					stopMu.Lock()
					fn := stopFn
					stopMu.Unlock()
					fn()
				})
				close(stopReturned)
				<-allowReturn
			}
		},
	})
	require.NoError(t, err)
	stopMu.Lock()
	stopFn = stop
	stopMu.Unlock()
	t.Cleanup(func() {
		stop()
		release()
		waitDone(t, p.Done())
	})

	require.NoError(t, os.WriteFile(path, []byte("a: [broken\n"), 0o600))

	select {
	case <-stopReturned:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("stop inside 100-frame recursive OnError deadlocked")
	}
	release()
	waitDone(t, p.Done())
}

func TestWatch_MutualStopInOnErrorDoesNotDeadlock(t *testing.T) {
	defer goleak.VerifyNone(t)

	dir1 := t.TempDir()
	path1 := filepath.Join(dir1, "app.yml")
	require.NoError(t, os.WriteFile(path1, []byte("a: 1\n"), 0o600))

	dir2 := t.TempDir()
	path2 := filepath.Join(dir2, "app.yml")
	require.NoError(t, os.WriteFile(path2, []byte("a: 1\n"), 0o600))

	p1 := New()
	p1.AddPath(dir1)
	require.NoError(t, p1.Load())

	p2 := New()
	p2.AddPath(dir2)
	require.NoError(t, p2.Load())

	var mu sync.Mutex
	var stop1, stop2 func()
	enteredBoth := make(chan struct{})
	allowFinish := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(allowFinish)
		})
	}
	t.Cleanup(release)

	var enteredCount atomic.Int64
	stopReturned1 := make(chan struct{})
	stopReturned2 := make(chan struct{})

	s1, err := p1.Watch(context.Background(), WatchOptions{
		Debounce: 15 * time.Millisecond,
		OnError: func(error) {
			if enteredCount.Add(1) == 2 {
				close(enteredBoth)
			} else {
				select {
				case <-enteredBoth:
				case <-allowFinish:
					return
				}
			}
			mu.Lock()
			fn := stop2
			mu.Unlock()
			fn()
			close(stopReturned1)
			<-allowFinish
		},
	})
	require.NoError(t, err)

	s2, err := p2.Watch(context.Background(), WatchOptions{
		Debounce: 15 * time.Millisecond,
		OnError: func(error) {
			if enteredCount.Add(1) == 2 {
				close(enteredBoth)
			} else {
				select {
				case <-enteredBoth:
				case <-allowFinish:
					return
				}
			}
			mu.Lock()
			fn := stop1
			mu.Unlock()
			fn()
			close(stopReturned2)
			<-allowFinish
		},
	})
	require.NoError(t, err)

	mu.Lock()
	stop1, stop2 = s1, s2
	mu.Unlock()

	t.Cleanup(func() {
		s1()
		s2()
		release()
		waitDone(t, p1.Done())
		waitDone(t, p2.Done())
	})

	require.NoError(t, os.WriteFile(path1, []byte("a: [broken\n"), 0o600))
	require.NoError(t, os.WriteFile(path2, []byte("a: [broken\n"), 0o600))

	select {
	case <-stopReturned1:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("mutual stop 1 deadlocked")
	}
	select {
	case <-stopReturned2:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("mutual stop 2 deadlocked")
	}

	release()
	waitDone(t, p1.Done())
	waitDone(t, p2.Done())
}

func TestWatch_StopWhileOnErrorBlockedReturnsImmediatelyAndSkipsPendingErrors(t *testing.T) {
	defer goleak.VerifyNone(t)

	for round := 0; round < 20; round++ {
		subDir := filepath.Join(t.TempDir(), "cfg")
		require.NoError(t, os.MkdirAll(subDir, 0o750))
		path := filepath.Join(subDir, "app.yml")
		require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

		p := New()
		p.AddPath(subDir)
		require.NoError(t, p.Load())

		enteredOnError := make(chan struct{})
		allowFinish := make(chan struct{})
		var releaseOnce sync.Once
		release := func() {
			releaseOnce.Do(func() {
				close(allowFinish)
			})
		}
		t.Cleanup(release)

		var errCalls atomic.Int64
		stop, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 5 * time.Millisecond,
			OnError: func(error) {
				if errCalls.Add(1) == 1 {
					close(enteredOnError)
					<-allowFinish
				}
			},
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			stop()
			release()
			waitDone(t, p.Done())
		})

		require.NoError(t, os.WriteFile(path, []byte("a: [broken\n"), 0o600))

		select {
		case <-enteredOnError:
		case <-time.After(3 * time.Second):
			release()
			t.Fatal("timed out waiting for OnError entry")
		}

		require.NoError(t, os.RemoveAll(subDir))

		stopDone := make(chan struct{})
		go func() {
			stop()
			close(stopDone)
		}()

		select {
		case <-stopDone:
		case <-time.After(2 * time.Second):
			release()
			t.Fatal("stop blocked on running OnError")
		}

		select {
		case <-p.Done():
			release()
			t.Fatal("Done closed while OnError was still blocked")
		default:
		}

		release()
		waitDone(t, p.Done())
		assert.Equal(t, int64(1), errCalls.Load())
	}
}

func TestReportWatchError_CanceledContext(t *testing.T) {
	t.Parallel()

	p := New()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var called atomic.Bool
	p.reportWatchError(ctx, WatchOptions{
		OnError: func(error) {
			called.Store(true)
		},
	}, errors.New("late error"))
	assert.False(t, called.Load())
}

func TestWatch_BlockedCallbackCoalescesAndRerunsWithLatestValue(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: v1\n"), 0o600))

	cleanupProviders(t)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(releaseFirst)
		})
	}
	t.Cleanup(release)

	seenValues := make(chan string, 8)
	var calls atomic.Int64

	config.OnChangedEvent(func() error {
		if calls.Add(1) == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		val, getErr := config.String("a")
		if getErr == nil {
			seenValues <- val
		}
		return nil
	})
	stopAdd, addDone := config.AddProviderWithContext(context.Background(), p)

	stopWatch, err := p.Watch(context.Background(), WatchOptions{Debounce: 15 * time.Millisecond})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopWatch()
		stopAdd()
		release()
		waitDone(t, p.Done())
		waitDone(t, addDone)
	})

	require.NoError(t, os.WriteFile(path, []byte("a: v2\n"), 0o600))
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first callback")
	}

	require.NoError(t, os.WriteFile(path, []byte("a: v3\n"), 0o600))
	require.Eventually(t, func() bool {
		v, getErr := p.Get("a")
		return getErr == nil && v == "v3"
	}, 3*time.Second, 5*time.Millisecond)

	require.NoError(t, os.WriteFile(path, []byte("a: v4\n"), 0o600))
	require.Eventually(t, func() bool {
		v, getErr := p.Get("a")
		return getErr == nil && v == "v4"
	}, 3*time.Second, 5*time.Millisecond)

	release()

	var last string
	require.Eventually(t, func() bool {
		for {
			select {
			case v := <-seenValues:
				last = v
			default:
				return calls.Load() >= 2 && last == "v4"
			}
		}
	}, 3*time.Second, 5*time.Millisecond)
}

func TestWatch_FixedPathAcrossMultipleAddPaths(t *testing.T) {
	d1 := t.TempDir()
	d2 := t.TempDir()
	p2 := filepath.Join(d2, "app.yml")
	require.NoError(t, os.WriteFile(p2, []byte("a: 1\n"), 0o600))

	t.Cleanup(config.RemoveAllPrividers)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	p := New()
	p.AddPath(d1)
	p.AddPath(d2)
	require.NoError(t, p.Load())

	changed := make(chan struct{}, 4)
	config.OnChangedEvent(func() error {
		changed <- struct{}{}
		return nil
	})
	stopAdd, addDone := config.AddProviderWithContext(context.Background(), p)

	stopWatch, err := p.Watch(context.Background(), WatchOptions{Debounce: 20 * time.Millisecond})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopWatch()
		stopAdd()
		waitDone(t, p.Done())
		waitDone(t, addDone)
	})

	require.NoError(t, os.WriteFile(filepath.Join(d1, "app.yml"), []byte("a: 999\n"), 0o600))
	require.NoError(t, os.WriteFile(p2, []byte("a: 2\n"), 0o600))

	waitForEvent(t, changed)
	require.Eventually(t, func() bool {
		v, getErr := p.Get("a")
		return getErr == nil && v == 2
	}, 3*time.Second, 5*time.Millisecond)

	require.NoError(t, p.Load())
	v, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, v)
}

func TestWatch_UnrelatedFileIgnored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	errCh := make(chan error, 4)
	var errCount atomic.Int64
	_, _, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 15 * time.Millisecond,
		OnError: func(err error) {
			errCount.Add(1)
			errCh <- err
		},
	})

	require.NoError(t, os.WriteFile(path, []byte("a: [broken\n"), 0o600))
	select {
	case <-errCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for error")
	}
	assert.Equal(t, int64(1), errCount.Load())

	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.yml"), []byte("x: 1\n"), 0o600))
	assert.Never(t, func() bool {
		return errCount.Load() > 1 || count.Load() > 0
	}, 60*time.Millisecond, 5*time.Millisecond)
}

func TestWatch_ConcurrentLoadAndWatchReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	var pad strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&pad, "pad_%02d: value_%02d\n", i, i)
	}
	padding := pad.String()
	require.NoError(t, os.WriteFile(path, []byte(fmt.Sprintf("a: 0\n%s", padding)), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	stop, err := p.Watch(context.Background(), WatchOptions{Debounce: 5 * time.Millisecond})
	require.NoError(t, err)
	t.Cleanup(func() {
		stop()
		waitDone(t, p.Done())
	})

	const rounds = 120
	stopCh := make(chan struct{})
	var loadersWg sync.WaitGroup
	var writerWg sync.WaitGroup
	var regressed atomic.Bool

	for i := 0; i < 4; i++ {
		loadersWg.Add(1)
		go func() {
			defer loadersWg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					_ = p.Load()
				}
			}
		}()
	}

	loadersWg.Add(1)
	go func() {
		defer loadersWg.Done()
		prev := 0
		for {
			select {
			case <-stopCh:
				return
			default:
				v, getErr := p.Get("a")
				if getErr == nil {
					if cur, ok := v.(int); ok {
						if cur < prev {
							regressed.Store(true)
						}
						if cur > prev {
							prev = cur
						}
					}
				}
			}
		}
	}()

	writerWg.Add(1)
	go func() {
		defer writerWg.Done()
		tmpPath := filepath.Join(dir, "app.yml.tmp")
		for i := 1; i <= rounds; i++ {
			body := fmt.Sprintf("a: %d\n%s", i, padding)
			_ = os.WriteFile(tmpPath, []byte(body), 0o600)
			_ = os.Rename(tmpPath, path)
		}
		close(stopCh)
	}()

	writerWg.Wait()
	loadersWg.Wait()

	assert.False(t, regressed.Load())
	require.NoError(t, p.Load())
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, rounds, val)
	assert.Equal(t, fmt.Sprintf("a: %d\n%s", rounds, padding), p.Content())
}

func TestFileProvider_DefaultPathWhenNoAddPath(t *testing.T) {
	origWD, err := os.Getwd()
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = os.Chdir(origWD)
	})

	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "config")
	require.NoError(t, os.MkdirAll(cfgDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "app.yml"), []byte("a: 77\n"), 0o600))
	require.NoError(t, os.Chdir(dir))

	p := New()
	require.NoError(t, p.Load())
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 77, val)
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
	waitDone(t, p.Done())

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
	t.Cleanup(func() {
		stop()
		waitDone(t, p.Done())
	})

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
	waitDone(t, p.Done())
	select {
	case v, ok := <-p.NotifyChange():
		if ok {
			_, closedOk := <-p.NotifyChange()
			require.False(t, closedOk)
			_ = v
		}
	default:
		t.Fatal("watcher event channel was not closed after Done closed")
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
	assert.Contains(t, secondErr.Error(), "already running")
	assert.Nil(t, secondStop)

	stop()
	waitDone(t, p.Done())

	thirdStop, thirdErr := p.Watch(context.Background(), WatchOptions{Debounce: 20 * time.Millisecond})
	require.Error(t, thirdErr)
	assert.Contains(t, thirdErr.Error(), "already stopped")
	assert.Nil(t, thirdStop)
}

func TestEffectiveDebounce(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input time.Duration
		want  time.Duration
	}{
		{name: "zero defaults to 2s", input: 0, want: DefaultWatchDebounce},
		{name: "negative defaults to 2s", input: -time.Second, want: DefaultWatchDebounce},
		{name: "positive custom kept", input: 15 * time.Millisecond, want: 15 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, effectiveDebounce(tt.input))
		})
	}
}

func TestFileProvider_ConcurrentLoadAndRead(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\nold: x\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	const iterations = 200
	stopCh := make(chan struct{})
	var readersWg sync.WaitGroup
	var writersWg sync.WaitGroup

	writersWg.Add(1)
	go func() {
		defer writersWg.Done()
		contents := []string{"a: 2\n", "a: [broken\n", "a: 3\nold: y\n"}
		for i := 0; i < iterations; i++ {
			_ = p.LoadContent(contents[i%len(contents)])
			_ = p.Load()
		}
		close(stopCh)
	}()

	for i := 0; i < 4; i++ {
		readersWg.Add(1)
		go func() {
			defer readersWg.Done()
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

	writersWg.Wait()
	readersWg.Wait()
}

func TestLoadContent_YAMLTypesCompatibility(t *testing.T) {
	t.Parallel()

	sample := `
nested:
  k1: v1
  sub:
    k2: 2
arr:
  - 1
  - two
  - three: 3
int_pos: 42
int_neg: -7
int_zero: 0
float_val: 3.14159
bool_true: true
bool_false: false
yes_word: yes
no_word: no
on_word: on
off_word: off
quoted_yes: "yes"
null_val: null
tilde_null: ~
empty_str: ""
literal_block: |
  line1
  line2
folded_block: >
  folded1
  folded2
ts_unquoted: 2026-12-16T10:00:00Z
date_unquoted: 2026-12-16
ts_quoted: "2026-12-16T10:00:00Z"
`

	p := New()
	require.NoError(t, p.LoadContent(sample))

	expected := map[string]interface{}{
		"nested": map[string]interface{}{
			"k1": "v1",
			"sub": map[string]interface{}{
				"k2": 2,
			},
		},
		"arr": []interface{}{
			1,
			"two",
			map[string]interface{}{
				"three": 3,
			},
		},
		"int_pos":       42,
		"int_neg":       -7,
		"int_zero":      0,
		"float_val":     3.14159,
		"bool_true":     true,
		"bool_false":    false,
		"yes_word":      "yes",
		"no_word":       "no",
		"on_word":       "on",
		"off_word":      "off",
		"quoted_yes":    "yes",
		"null_val":      nil,
		"tilde_null":    nil,
		"empty_str":     "",
		"literal_block": "line1\nline2\n",
		"folded_block":  "folded1 folded2\n",
		"ts_unquoted":   time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC),
		"date_unquoted": time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC),
		"ts_quoted":     "2026-12-16T10:00:00Z",
	}

	raw, err := p.Get("")
	require.NoError(t, err)
	assert.True(t, reflect.DeepEqual(expected, raw), "got %#v, want %#v", raw, expected)
	t.Logf("yaml_cache_snapshot: %#v", raw)
}

func TestWatch_SymlinkTargetInOtherDirectory(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})

	root := t.TempDir()
	linkDir := filepath.Join(root, "conf")
	targetDir := filepath.Join(root, "releases", "v1")
	require.NoError(t, os.MkdirAll(linkDir, 0o750))
	require.NoError(t, os.MkdirAll(targetDir, 0o750))

	targetPath := filepath.Join(targetDir, "app.yml")
	require.NoError(t, os.WriteFile(targetPath, []byte("a: 1\n"), 0o600))
	require.NoError(t, os.Symlink(targetPath, filepath.Join(linkDir, "app.yml")))

	p, changed, count, _ := setupWatchedConfig(t, linkDir, WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	require.NoError(t, os.WriteFile(targetPath, []byte("a: 2\n"), 0o600))
	waitForEvent(t, changed)
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	assert.Equal(t, int64(1), count.Load())

	require.NoError(t, os.WriteFile(filepath.Join(targetDir, "other.yml"), []byte("x: 1\n"), 0o600))
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)

	require.NoError(t, os.WriteFile(targetPath, []byte("a: 3\n"), 0o600))
	waitForEvent(t, changed)
	val, err = p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 3, val)
	assert.Equal(t, int64(2), count.Load())
}

func TestWatch_SymlinkIntermediateDirSwap(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})

	root := t.TempDir()
	linkDir := filepath.Join(root, "conf")
	v1Dir := filepath.Join(root, "v1")
	v2Dir := filepath.Join(root, "v2")
	require.NoError(t, os.MkdirAll(linkDir, 0o750))
	require.NoError(t, os.MkdirAll(v1Dir, 0o750))
	require.NoError(t, os.MkdirAll(v2Dir, 0o750))

	require.NoError(t, os.WriteFile(filepath.Join(v1Dir, "app.yml"), []byte("a: 1\n"), 0o600))
	v2File := filepath.Join(v2Dir, "app.yml")
	require.NoError(t, os.WriteFile(v2File, []byte("a: 2\n"), 0o600))

	currentLink := filepath.Join(linkDir, "current")
	require.NoError(t, os.Symlink(v1Dir, currentLink))
	require.NoError(t, os.Symlink(filepath.Join("current", "app.yml"), filepath.Join(linkDir, "app.yml")))

	p, changed, count, _ := setupWatchedConfig(t, linkDir, WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	tmpLink := filepath.Join(linkDir, "current_tmp")
	require.NoError(t, os.Symlink(v2Dir, tmpLink))
	require.NoError(t, os.Rename(tmpLink, currentLink))

	waitForEvent(t, changed)
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	assert.Equal(t, int64(1), count.Load())

	require.NoError(t, os.WriteFile(v2File, []byte("a: 3\n"), 0o600))
	waitForEvent(t, changed)
	val, err = p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 3, val)
	assert.Equal(t, int64(2), count.Load())
}

func TestWatch_SymlinkDataSwapAndEditNewTarget(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})

	dir := t.TempDir()
	v1Dir := filepath.Join(dir, "..v1")
	v2Dir := filepath.Join(dir, "..v2")
	require.NoError(t, os.MkdirAll(v1Dir, 0o750))
	require.NoError(t, os.MkdirAll(v2Dir, 0o750))

	require.NoError(t, os.WriteFile(filepath.Join(v1Dir, "app.yml"), []byte("a: 1\n"), 0o600))
	v2File := filepath.Join(v2Dir, "app.yml")
	require.NoError(t, os.WriteFile(v2File, []byte("a: 2\n"), 0o600))

	dataLink := filepath.Join(dir, "..data")
	require.NoError(t, os.Symlink("..v1", dataLink))
	require.NoError(t, os.Symlink(filepath.Join("..data", "app.yml"), filepath.Join(dir, "app.yml")))

	p, changed, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	tmpLink := filepath.Join(dir, "..data_tmp")
	require.NoError(t, os.Symlink("..v2", tmpLink))
	require.NoError(t, os.Rename(tmpLink, dataLink))

	waitForEvent(t, changed)
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	assert.Equal(t, int64(1), count.Load())

	require.NoError(t, os.RemoveAll(v1Dir))
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)

	require.NoError(t, os.WriteFile(v2File, []byte("a: 3\n"), 0o600))

	waitForEvent(t, changed)
	val, err = p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 3, val)
	assert.Equal(t, int64(2), count.Load())

	assert.Never(t, func() bool {
		return count.Load() > 2
	}, 60*time.Millisecond, 5*time.Millisecond)
}

func TestWatch_SymlinkTargetInSameDirectoryDifferentName(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})

	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.yml")
	require.NoError(t, os.WriteFile(realPath, []byte("a: 1\n"), 0o600))
	require.NoError(t, os.Symlink("real.yml", filepath.Join(dir, "app.yml")))

	p, changed, count, _ := setupWatchedConfig(t, dir, WatchOptions{
		Debounce: 20 * time.Millisecond,
	})

	require.NoError(t, os.WriteFile(realPath, []byte("a: 2\n"), 0o600))
	waitForEvent(t, changed)
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	assert.Equal(t, int64(1), count.Load())

	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.yml"), []byte("x: 9\n"), 0o600))
	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 60*time.Millisecond, 5*time.Millisecond)

	require.NoError(t, os.WriteFile(realPath, []byte("a: 3\n"), 0o600))
	waitForEvent(t, changed)
	val, err = p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 3, val)
	assert.Equal(t, int64(2), count.Load())
}

func TestWatch_SymlinkBrokenTemporarilyReportsOnceAndRecovers(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})

	root := t.TempDir()
	linkDir := filepath.Join(root, "conf")
	v1Dir := filepath.Join(root, "v1")
	v2Dir := filepath.Join(root, "v2")
	require.NoError(t, os.MkdirAll(linkDir, 0o750))
	require.NoError(t, os.MkdirAll(v1Dir, 0o750))
	require.NoError(t, os.MkdirAll(v2Dir, 0o750))

	require.NoError(t, os.WriteFile(filepath.Join(v1Dir, "app.yml"), []byte("a: 1\n"), 0o600))
	v2File := filepath.Join(v2Dir, "app.yml")
	require.NoError(t, os.WriteFile(v2File, []byte("a: 2\n"), 0o600))

	linkPath := filepath.Join(linkDir, "app.yml")
	require.NoError(t, os.Symlink(filepath.Join(v1Dir, "app.yml"), linkPath))

	errCh := make(chan error, 8)
	var errCount atomic.Int64
	p, changed, count, _ := setupWatchedConfig(t, linkDir, WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(err error) {
			errCount.Add(1)
			errCh <- err
		},
	})

	require.NoError(t, os.Remove(linkPath))
	select {
	case err := <-errCh:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for resolution error")
	}

	select {
	case <-p.Done():
		t.Fatal("watch terminated when symlink temporarily disappeared")
	default:
	}

	assert.Equal(t, int64(0), count.Load())
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 1, val)

	require.NoError(t, os.WriteFile(filepath.Join(linkDir, "other.yml"), []byte("x: 1\n"), 0o600))
	assert.Never(t, func() bool {
		return errCount.Load() > 1 || count.Load() > 0
	}, 60*time.Millisecond, 5*time.Millisecond)

	require.NoError(t, os.Symlink(v2File, linkPath))
	waitForEvent(t, changed)
	val, err = p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	assert.Equal(t, int64(1), count.Load())
	assert.Equal(t, int64(1), errCount.Load())

	require.NoError(t, os.WriteFile(v2File, []byte("a: 3\n"), 0o600))
	waitForEvent(t, changed)
	val, err = p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 3, val)
	assert.Equal(t, int64(2), count.Load())
	assert.Equal(t, int64(1), errCount.Load())
}

type injectableWatcher struct {
	inner          *fsnotify.Watcher
	eventsCh       chan fsnotify.Event
	errorsCh       chan error
	injectedErrCh  chan error
	closeEventsReq chan struct{}
	closeErrorsReq chan struct{}
	dropEvents     atomic.Bool
	droppedCount   atomic.Int64
	dropNotify     chan struct{}
	barrierBase    string
	addMu          sync.Mutex
	failAddDir     string
	failAddErr     error
	closeOnce      sync.Once
	stopCh         chan struct{}
	wg             sync.WaitGroup
}

func newInjectableWatcher() (*injectableWatcher, error) {
	inner, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := &injectableWatcher{
		inner:          inner,
		eventsCh:       make(chan fsnotify.Event, 64),
		errorsCh:       make(chan error, 16),
		injectedErrCh:  make(chan error, 16),
		closeEventsReq: make(chan struct{}, 1),
		closeErrorsReq: make(chan struct{}, 1),
		stopCh:         make(chan struct{}),
	}
	w.wg.Add(1)
	go w.forward()
	return w, nil
}

func (w *injectableWatcher) forward() {
	defer w.wg.Done()
	eventsClosed := false
	errorsClosed := false
	defer func() {
		if !eventsClosed {
			close(w.eventsCh)
		}
		if !errorsClosed {
			close(w.errorsCh)
		}
	}()

	innerEvents := w.inner.Events
	innerErrors := w.inner.Errors
	injectedErrCh := w.injectedErrCh

	for {
		select {
		case <-w.stopCh:
			return
		case <-w.closeEventsReq:
			if !eventsClosed {
				close(w.eventsCh)
				eventsClosed = true
				innerEvents = nil
			}
		case <-w.closeErrorsReq:
			if !errorsClosed {
				close(w.errorsCh)
				errorsClosed = true
				innerErrors = nil
				injectedErrCh = nil
			}
		case ev, ok := <-innerEvents:
			if !ok {
				return
			}
			if w.dropEvents.Load() {
				w.droppedCount.Add(1)
				if w.dropNotify != nil && filepath.Base(ev.Name) == w.barrierBase {
					select {
					case w.dropNotify <- struct{}{}:
					default:
					}
				}
				continue
			}
			select {
			case w.eventsCh <- ev:
			case <-w.stopCh:
				return
			}
		case err, ok := <-innerErrors:
			if !ok {
				return
			}
			select {
			case w.errorsCh <- err:
			case <-w.stopCh:
				return
			}
		case err := <-injectedErrCh:
			select {
			case w.errorsCh <- err:
			case <-w.stopCh:
				return
			}
		}
	}
}

func (w *injectableWatcher) closeEvents() {
	select {
	case w.closeEventsReq <- struct{}{}:
	case <-w.stopCh:
	}
}

func (w *injectableWatcher) closeErrors() {
	select {
	case w.closeErrorsReq <- struct{}{}:
	case <-w.stopCh:
	}
}

func (w *injectableWatcher) injectError(err error) {
	select {
	case w.injectedErrCh <- err:
	case <-w.stopCh:
	}
}

func (w *injectableWatcher) setAddError(dir string, err error) {
	w.addMu.Lock()
	w.failAddDir = filepath.Clean(dir)
	w.failAddErr = err
	w.addMu.Unlock()
}

func (w *injectableWatcher) Add(name string) error {
	w.addMu.Lock()
	err := w.failAddErr
	match := err != nil && filepath.Clean(name) == w.failAddDir
	w.addMu.Unlock()
	if match {
		return err
	}
	return w.inner.Add(name)
}

func (w *injectableWatcher) Remove(name string) error {
	return w.inner.Remove(name)
}

func (w *injectableWatcher) Close() error {
	var err error
	w.closeOnce.Do(func() {
		close(w.stopCh)
		err = w.inner.Close()
		w.wg.Wait()
	})
	return err
}

func (w *injectableWatcher) Events() <-chan fsnotify.Event {
	return w.eventsCh
}

func (w *injectableWatcher) Errors() <-chan error {
	return w.errorsCh
}

func TestWatch_OverflowReloadsAndContinues(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})
	cleanupProviders(t)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	dir := t.TempDir()
	v1Dir := filepath.Join(dir, "..v1")
	v2Dir := filepath.Join(dir, "..v2")
	require.NoError(t, os.MkdirAll(v1Dir, 0o750))
	require.NoError(t, os.MkdirAll(v2Dir, 0o750))

	require.NoError(t, os.WriteFile(filepath.Join(v1Dir, "app.yml"), []byte("a: 1\n"), 0o600))
	v2File := filepath.Join(v2Dir, "app.yml")
	require.NoError(t, os.WriteFile(v2File, []byte("a: 2\n"), 0o600))

	dataLink := filepath.Join(dir, "..data")
	require.NoError(t, os.Symlink("..v1", dataLink))
	require.NoError(t, os.Symlink(filepath.Join("..data", "app.yml"), filepath.Join(dir, "app.yml")))

	iw, err := newInjectableWatcher()
	require.NoError(t, err)
	iw.dropNotify = make(chan struct{}, 4)
	iw.barrierBase = ".barrier"

	p := New()
	p.AddPath(dir)
	p.newWatcher = func() (dirWatcher, error) {
		return iw, nil
	}
	require.NoError(t, p.Load())

	var count atomic.Int64
	changed := make(chan struct{}, 8)
	config.OnChangedEvent(func() error {
		count.Add(1)
		changed <- struct{}{}
		return nil
	})
	stopAdd, addDone := config.AddProviderWithContext(context.Background(), p)

	errCh := make(chan error, 8)
	var errCount atomic.Int64
	stopWatch, err := p.Watch(context.Background(), WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(watchErr error) {
			errCount.Add(1)
			errCh <- watchErr
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopWatch()
		stopAdd()
		waitDone(t, p.Done())
		waitDone(t, addDone)
	})

	iw.dropEvents.Store(true)
	tmpLink := filepath.Join(dir, "..data_tmp")
	require.NoError(t, os.Symlink("..v2", tmpLink))
	require.NoError(t, os.Rename(tmpLink, dataLink))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".barrier"), []byte("1"), 0o600))
	select {
	case <-iw.dropNotify:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for dropped barrier event")
	}
	require.GreaterOrEqual(t, iw.droppedCount.Load(), int64(2))

	iw.injectError(fsnotify.ErrEventOverflow)

	select {
	case watchErr := <-errCh:
		require.ErrorIs(t, watchErr, fsnotify.ErrEventOverflow)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for overflow error")
	}

	waitForEvent(t, changed)
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	assert.Equal(t, int64(1), count.Load())
	assert.Equal(t, int64(1), errCount.Load())

	select {
	case <-p.Done():
		t.Fatal("watch terminated on ErrEventOverflow")
	default:
	}

	iw.dropEvents.Store(false)
	require.NoError(t, os.WriteFile(v2File, []byte("a: 3\n"), 0o600))

	waitForEvent(t, changed)
	val, err = p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 3, val)
	assert.Equal(t, int64(2), count.Load())
	assert.Equal(t, int64(1), errCount.Load())
}

func TestWatch_NonOverflowWatcherErrorStopsWatch(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))

	iw, err := newInjectableWatcher()
	require.NoError(t, err)

	p := New()
	p.AddPath(dir)
	p.newWatcher = func() (dirWatcher, error) {
		return iw, nil
	}
	require.NoError(t, p.Load())

	errCh := make(chan error, 4)
	stopWatch, err := p.Watch(context.Background(), WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(watchErr error) {
			errCh <- watchErr
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopWatch()
		waitDone(t, p.Done())
	})

	sentinel := errors.New("watcher failed")
	iw.injectError(sentinel)

	select {
	case watchErr := <-errCh:
		require.ErrorIs(t, watchErr, sentinel)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for non-overflow watcher error")
	}

	waitDone(t, p.Done())
	select {
	case _, ok := <-p.NotifyChange():
		require.False(t, ok)
	default:
		t.Fatal("NotifyChange was not closed after Done closed")
	}
}

func TestWatch_TargetDirAddFailureRetriesOnNextEvent(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})
	cleanupProviders(t)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	root := t.TempDir()
	linkDir := filepath.Join(root, "conf")
	v1Dir := filepath.Join(root, "v1")
	v2Dir := filepath.Join(root, "v2")
	require.NoError(t, os.MkdirAll(linkDir, 0o750))
	require.NoError(t, os.MkdirAll(v1Dir, 0o750))
	require.NoError(t, os.MkdirAll(v2Dir, 0o750))

	require.NoError(t, os.WriteFile(filepath.Join(v1Dir, "app.yml"), []byte("a: 1\n"), 0o600))
	v2File := filepath.Join(v2Dir, "app.yml")
	require.NoError(t, os.WriteFile(v2File, []byte("a: 2\n"), 0o600))

	linkPath := filepath.Join(linkDir, "app.yml")
	require.NoError(t, os.Symlink(filepath.Join(v1Dir, "app.yml"), linkPath))

	iw, err := newInjectableWatcher()
	require.NoError(t, err)

	p := New()
	p.AddPath(linkDir)
	p.newWatcher = func() (dirWatcher, error) {
		return iw, nil
	}
	require.NoError(t, p.Load())

	var count atomic.Int64
	changed := make(chan struct{}, 8)
	config.OnChangedEvent(func() error {
		count.Add(1)
		changed <- struct{}{}
		return nil
	})
	stopAdd, addDone := config.AddProviderWithContext(context.Background(), p)

	errCh := make(chan error, 8)
	var errCount atomic.Int64
	stopWatch, err := p.Watch(context.Background(), WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(watchErr error) {
			errCount.Add(1)
			errCh <- watchErr
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopWatch()
		stopAdd()
		waitDone(t, p.Done())
		waitDone(t, addDone)
	})

	addErr := errors.New("injected add failure")
	iw.setAddError(v2Dir, addErr)

	tmpLink := filepath.Join(linkDir, "app.yml.tmp")
	require.NoError(t, os.Symlink(v2File, tmpLink))
	require.NoError(t, os.Rename(tmpLink, linkPath))

	select {
	case watchErr := <-errCh:
		require.ErrorIs(t, watchErr, addErr)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for injected add error")
	}

	assert.Never(t, func() bool {
		return count.Load() > 0
	}, 60*time.Millisecond, 5*time.Millisecond)
	iw.setAddError("", nil)
	baseErrCount := errCount.Load()

	require.NoError(t, os.WriteFile(filepath.Join(linkDir, "other.yml"), []byte("x: 1\n"), 0o600))
	waitForEvent(t, changed)
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	assert.Equal(t, int64(1), count.Load())
	assert.Equal(t, baseErrCount, errCount.Load())

	require.NoError(t, os.WriteFile(v2File, []byte("a: 3\n"), 0o600))
	waitForEvent(t, changed)
	val, err = p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 3, val)
	assert.Equal(t, int64(2), count.Load())
}

func TestReResolve_AddFailurePreservesTargetPathAndRetries(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	linkDir := filepath.Join(root, "conf")
	v1Dir := filepath.Join(root, "v1")
	v2Dir := filepath.Join(root, "v2")
	require.NoError(t, os.MkdirAll(linkDir, 0o750))
	require.NoError(t, os.MkdirAll(v1Dir, 0o750))
	require.NoError(t, os.MkdirAll(v2Dir, 0o750))

	v1File := filepath.Join(v1Dir, "first.yml")
	v2File := filepath.Join(v2Dir, "second.yml")
	require.NoError(t, os.WriteFile(v1File, []byte("a: 1\n"), 0o600))
	require.NoError(t, os.WriteFile(v2File, []byte("a: 2\n"), 0o600))

	linkPath := filepath.Join(linkDir, "app.yml")
	require.NoError(t, os.Symlink(v1File, linkPath))

	iw, err := newInjectableWatcher()
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = iw.Close()
	})

	targets, err := initWatchTargets(linkPath, iw)
	require.NoError(t, err)
	require.Equal(t, v1File, targets.targetPath)
	require.Equal(t, v1Dir, targets.watchedTargetDir)

	addErr := errors.New("add failed")
	iw.setAddError(v2Dir, addErr)

	tmpLink := filepath.Join(linkDir, "app.yml.tmp")
	require.NoError(t, os.Symlink(v2File, tmpLink))
	require.NoError(t, os.Rename(tmpLink, linkPath))

	reload, gotErr := targets.handleEvent(fsnotify.Event{Name: linkPath, Op: fsnotify.Create}, iw)
	require.ErrorIs(t, gotErr, addErr)
	assert.False(t, reload)
	assert.Equal(t, v1File, targets.targetPath)
	assert.Equal(t, "first.yml", targets.targetName)
	assert.Equal(t, v1Dir, targets.watchedTargetDir)
	assert.True(t, targets.resolveFailed)

	iw.setAddError("", nil)
	reload, gotErr = targets.handleEvent(fsnotify.Event{Name: filepath.Join(linkDir, "other.yml"), Op: fsnotify.Create}, iw)
	require.NoError(t, gotErr)
	assert.True(t, reload)
	assert.Equal(t, v2File, targets.targetPath)
	assert.Equal(t, "second.yml", targets.targetName)
	assert.Equal(t, v2Dir, targets.watchedTargetDir)
	assert.False(t, targets.resolveFailed)
}

type stubDirWatcher struct {
	eventsCh  chan fsnotify.Event
	errorsCh  chan error
	closeOnce sync.Once
}

func newStubDirWatcher() *stubDirWatcher {
	return &stubDirWatcher{
		eventsCh: make(chan fsnotify.Event),
		errorsCh: make(chan error),
	}
}

func (w *stubDirWatcher) Add(string) error {
	return nil
}

func (w *stubDirWatcher) Remove(string) error {
	return nil
}

func (w *stubDirWatcher) Close() error {
	w.closeOnce.Do(func() {
		close(w.eventsCh)
		close(w.errorsCh)
	})
	return nil
}

func (w *stubDirWatcher) Events() <-chan fsnotify.Event {
	return w.eventsCh
}

func (w *stubDirWatcher) Errors() <-chan error {
	return w.errorsCh
}

func TestWatch_RegularFileTemporaryGapDebouncesWithoutSpuriousError(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})
	cleanupProviders(t)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	backup := filepath.Join(dir, "app.yml~")
	require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))

	synctest.Test(t, func(t *testing.T) {
		w := newStubDirWatcher()

		p := New()
		p.AddPath(dir)
		p.newWatcher = func() (dirWatcher, error) {
			return w, nil
		}
		require.NoError(t, p.Load())

		var count atomic.Int64
		changed := make(chan struct{}, 8)
		config.OnChangedEvent(func() error {
			count.Add(1)
			changed <- struct{}{}
			return nil
		})
		stopAdd, addDone := config.AddProviderWithContext(context.Background(), p)

		var errCount atomic.Int64
		stopWatch, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 20 * time.Millisecond,
			OnError: func(error) {
				errCount.Add(1)
			},
		})
		require.NoError(t, err)
		defer func() {
			stopWatch()
			stopAdd()
			<-p.Done()
			<-addDone
			config.RemoveAllPrividers()
			_ = config.WaitProviders(context.Background())
		}()

		require.NoError(t, os.Rename(path, backup))
		w.eventsCh <- fsnotify.Event{Name: path, Op: fsnotify.Rename}
		synctest.Wait()

		assert.Equal(t, int64(0), errCount.Load())

		require.NoError(t, os.WriteFile(path, []byte("a: 2\n"), 0o600))
		w.eventsCh <- fsnotify.Event{Name: path, Op: fsnotify.Create}
		synctest.Wait()

		<-changed
		val, err := p.Get("a")
		require.NoError(t, err)
		assert.Equal(t, 2, val)
		assert.Equal(t, int64(1), count.Load())
		assert.Equal(t, int64(0), errCount.Load())
	})
}

func TestWatch_OverflowWhenSymlinkBrokenReportsResolveError(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})
	cleanupProviders(t)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	root := t.TempDir()
	linkDir := filepath.Join(root, "conf")
	v1Dir := filepath.Join(root, "v1")
	v2Dir := filepath.Join(root, "v2")
	require.NoError(t, os.MkdirAll(linkDir, 0o750))
	require.NoError(t, os.MkdirAll(v1Dir, 0o750))
	require.NoError(t, os.MkdirAll(v2Dir, 0o750))

	require.NoError(t, os.WriteFile(filepath.Join(v1Dir, "app.yml"), []byte("a: 1\n"), 0o600))
	v2File := filepath.Join(v2Dir, "app.yml")
	require.NoError(t, os.WriteFile(v2File, []byte("a: 2\n"), 0o600))

	linkPath := filepath.Join(linkDir, "app.yml")
	require.NoError(t, os.Symlink(filepath.Join(v1Dir, "app.yml"), linkPath))

	iw, err := newInjectableWatcher()
	require.NoError(t, err)
	iw.dropNotify = make(chan struct{}, 4)
	iw.barrierBase = ".barrier"

	p := New()
	p.AddPath(linkDir)
	p.newWatcher = func() (dirWatcher, error) {
		return iw, nil
	}
	require.NoError(t, p.Load())

	var count atomic.Int64
	changed := make(chan struct{}, 8)
	config.OnChangedEvent(func() error {
		count.Add(1)
		changed <- struct{}{}
		return nil
	})
	stopAdd, addDone := config.AddProviderWithContext(context.Background(), p)

	errCh := make(chan error, 8)
	stopWatch, err := p.Watch(context.Background(), WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(watchErr error) {
			errCh <- watchErr
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopWatch()
		stopAdd()
		waitDone(t, p.Done())
		waitDone(t, addDone)
	})

	iw.dropEvents.Store(true)
	require.NoError(t, os.Remove(linkPath))
	require.NoError(t, os.WriteFile(filepath.Join(linkDir, ".barrier"), []byte("1"), 0o600))
	select {
	case <-iw.dropNotify:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for dropped barrier event")
	}

	iw.injectError(fsnotify.ErrEventOverflow)

	var gotOverflow, gotNotExist bool
	for i := 0; i < 2; i++ {
		select {
		case watchErr := <-errCh:
			if errors.Is(watchErr, fsnotify.ErrEventOverflow) {
				gotOverflow = true
			}
			if errors.Is(watchErr, os.ErrNotExist) {
				gotNotExist = true
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for overflow and resolve errors")
		}
	}
	assert.True(t, gotOverflow)
	assert.True(t, gotNotExist)

	select {
	case <-p.Done():
		t.Fatal("watch terminated on overflow with broken symlink")
	default:
	}

	iw.dropEvents.Store(false)
	require.NoError(t, os.Symlink(v2File, linkPath))
	waitForEvent(t, changed)
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	assert.Equal(t, int64(1), count.Load())
}

func waitForTargetDirRemovedError(t *testing.T, errCh <-chan error) {
	t.Helper()

	deadline := time.After(3 * time.Second)
	for {
		select {
		case watchErr := <-errCh:
			if watchErr != nil && strings.Contains(watchErr.Error(), "watch target directory removed") {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for target directory removal error")
		}
	}
}

func TestWatch_TargetDirRemovalCancelsPendingReloadInSynctest(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})
	cleanupProviders(t)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	root := t.TempDir()
	linkDir := filepath.Join(root, "conf")
	targetDir := filepath.Join(root, "releases", "v1")
	require.NoError(t, os.MkdirAll(linkDir, 0o750))
	require.NoError(t, os.MkdirAll(targetDir, 0o750))

	targetFile := filepath.Join(targetDir, "app.yml")
	require.NoError(t, os.WriteFile(targetFile, []byte("a: 1\n"), 0o600))
	require.NoError(t, os.Symlink(targetFile, filepath.Join(linkDir, "app.yml")))

	synctest.Test(t, func(t *testing.T) {
		w := newStubDirWatcher()
		p := New()
		p.AddPath(linkDir)
		p.newWatcher = func() (dirWatcher, error) {
			return w, nil
		}
		require.NoError(t, p.Load())

		changed := make(chan struct{}, 8)
		config.OnChangedEvent(func() error {
			changed <- struct{}{}
			return nil
		})
		stopAdd, addDone := config.AddProviderWithContext(context.Background(), p)

		errCh := make(chan error, 8)
		stopWatch, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 20 * time.Millisecond,
			OnError: func(watchErr error) {
				errCh <- watchErr
			},
		})
		require.NoError(t, err)
		defer func() {
			stopWatch()
			stopAdd()
			<-p.Done()
			<-addDone
			config.RemoveAllPrividers()
			_ = config.WaitProviders(context.Background())
		}()

		require.NoError(t, os.RemoveAll(targetDir))
		w.eventsCh <- fsnotify.Event{Name: targetFile, Op: fsnotify.Remove}
		synctest.Wait()
		w.eventsCh <- fsnotify.Event{Name: targetDir, Op: fsnotify.Remove}
		synctest.Wait()

		watchErr := <-errCh
		assert.Contains(t, watchErr.Error(), "watch target directory removed")

		<-time.After(100 * time.Millisecond)
		synctest.Wait()

		select {
		case extraErr := <-errCh:
			t.Fatalf("unexpected second error: %v", extraErr)
		default:
		}
		select {
		case <-changed:
			t.Fatal("unexpected change event after target directory removal")
		default:
		}

		require.NoError(t, os.MkdirAll(targetDir, 0o750))
		require.NoError(t, os.WriteFile(targetFile, []byte("a: 2\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(linkDir, "other.yml"), []byte("x: 1\n"), 0o600))
		w.eventsCh <- fsnotify.Event{Name: filepath.Join(linkDir, "other.yml"), Op: fsnotify.Create}
		synctest.Wait()

		<-changed
		val, err := p.Get("a")
		require.NoError(t, err)
		assert.Equal(t, 2, val)
	})
}

func TestWatch_TargetDirRemovedAndRecreatedRewatchesOnLinkEvent(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})

	root := t.TempDir()
	linkDir := filepath.Join(root, "conf")
	targetDir := filepath.Join(root, "releases", "v1")
	require.NoError(t, os.MkdirAll(linkDir, 0o750))
	require.NoError(t, os.MkdirAll(targetDir, 0o750))

	targetFile := filepath.Join(targetDir, "app.yml")
	require.NoError(t, os.WriteFile(targetFile, []byte("a: 1\n"), 0o600))
	require.NoError(t, os.Symlink(targetFile, filepath.Join(linkDir, "app.yml")))

	errCh := make(chan error, 8)
	p, changed, count, _ := setupWatchedConfig(t, linkDir, WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(watchErr error) {
			errCh <- watchErr
		},
	})

	require.NoError(t, os.RemoveAll(targetDir))
	waitForTargetDirRemovedError(t, errCh)

	select {
	case <-p.Done():
		t.Fatal("watch terminated when target directory was removed")
	default:
	}

	require.NoError(t, os.MkdirAll(targetDir, 0o750))
	require.NoError(t, os.WriteFile(targetFile, []byte("a: 2\n"), 0o600))

	require.NoError(t, os.WriteFile(filepath.Join(linkDir, "other.yml"), []byte("x: 1\n"), 0o600))
	waitForEvent(t, changed)
	val, err := p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 2, val)
	baseCount := count.Load()

	require.NoError(t, os.WriteFile(targetFile, []byte("a: 3\n"), 0o600))
	waitForEvent(t, changed)
	val, err = p.Get("a")
	require.NoError(t, err)
	assert.Equal(t, 3, val)
	assert.Equal(t, baseCount+1, count.Load())
}

func TestWatch_RemovedTargetDirSameNameInLinkDirIgnored(t *testing.T) {
	t.Cleanup(func() {
		goleak.VerifyNone(t)
	})
	cleanupProviders(t)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	root := t.TempDir()
	linkDir := filepath.Join(root, "conf")
	targetDir := filepath.Join(root, "rel")
	require.NoError(t, os.MkdirAll(linkDir, 0o750))
	require.NoError(t, os.MkdirAll(targetDir, 0o750))

	targetFile := filepath.Join(targetDir, "real.yml")
	require.NoError(t, os.WriteFile(targetFile, []byte("a: 1\n"), 0o600))
	require.NoError(t, os.Symlink(targetFile, filepath.Join(linkDir, "app.yml")))

	synctest.Test(t, func(t *testing.T) {
		w := newStubDirWatcher()
		p := New()
		p.AddPath(linkDir)
		p.newWatcher = func() (dirWatcher, error) {
			return w, nil
		}
		require.NoError(t, p.Load())

		var count atomic.Int64
		changed := make(chan struct{}, 8)
		config.OnChangedEvent(func() error {
			count.Add(1)
			changed <- struct{}{}
			return nil
		})
		stopAdd, addDone := config.AddProviderWithContext(context.Background(), p)

		errCh := make(chan error, 8)
		var errCount atomic.Int64
		stopWatch, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 20 * time.Millisecond,
			OnError: func(watchErr error) {
				errCount.Add(1)
				errCh <- watchErr
			},
		})
		require.NoError(t, err)
		defer func() {
			stopWatch()
			stopAdd()
			<-p.Done()
			<-addDone
			config.RemoveAllPrividers()
			_ = config.WaitProviders(context.Background())
		}()

		require.NoError(t, os.RemoveAll(targetDir))
		w.eventsCh <- fsnotify.Event{Name: targetDir, Op: fsnotify.Remove}
		synctest.Wait()

		watchErr := <-errCh
		assert.Contains(t, watchErr.Error(), "watch target directory removed")

		errCountAfterRemove := errCount.Load()
		sameNameInLinkDir := filepath.Join(linkDir, "real.yml")
		require.NoError(t, os.WriteFile(sameNameInLinkDir, []byte("a: 999\n"), 0o600))
		w.eventsCh <- fsnotify.Event{Name: sameNameInLinkDir, Op: fsnotify.Create}
		synctest.Wait()
		require.NoError(t, os.WriteFile(sameNameInLinkDir, []byte("a: 998\n"), 0o600))
		w.eventsCh <- fsnotify.Event{Name: sameNameInLinkDir, Op: fsnotify.Write}
		synctest.Wait()

		<-time.After(100 * time.Millisecond)
		synctest.Wait()
		assert.Equal(t, errCountAfterRemove, errCount.Load())
		assert.Equal(t, int64(0), count.Load())

		require.NoError(t, os.MkdirAll(targetDir, 0o750))
		require.NoError(t, os.WriteFile(targetFile, []byte("a: 2\n"), 0o600))
		otherFile := filepath.Join(linkDir, "other.yml")
		require.NoError(t, os.WriteFile(otherFile, []byte("x: 1\n"), 0o600))
		w.eventsCh <- fsnotify.Event{Name: otherFile, Op: fsnotify.Create}
		synctest.Wait()

		<-changed
		val, err := p.Get("a")
		require.NoError(t, err)
		assert.Equal(t, 2, val)
		assert.Equal(t, int64(1), count.Load())
		assert.Equal(t, errCountAfterRemove, errCount.Load())
	})
}

func TestWatch_WatchErr(t *testing.T) {
	t.Parallel()

	t.Run("nil before watch starts and on failed start", func(t *testing.T) {
		t.Parallel()

		var nilProvider *FileProvider
		require.NoError(t, nilProvider.WatchErr())

		p := New()
		require.NoError(t, p.WatchErr())

		_, err := p.Watch(nil, WatchOptions{}) //nolint:staticcheck // intentionally testing nil context handling
		require.Error(t, err)
		require.NoError(t, p.WatchErr())

		missingDir := filepath.Join(t.TempDir(), "missing")
		p.AddPath(missingDir)
		_, err = p.Watch(context.Background(), WatchOptions{})
		require.Error(t, err)
		require.NoError(t, p.WatchErr())
	})

	t.Run("nil before Done closes including inside OnError and under concurrent reads", func(t *testing.T) {
		t.Parallel()

		subDir := filepath.Join(t.TempDir(), "cfg")
		require.NoError(t, os.MkdirAll(subDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(subDir, "app.yml"), []byte("a: 1\n"), 0o600))

		iw, err := newInjectableWatcher()
		require.NoError(t, err)

		p := New()
		p.AddPath(subDir)
		p.newWatcher = func() (dirWatcher, error) {
			return iw, nil
		}
		require.NoError(t, p.Load())

		inOnError := make(chan struct{})
		releaseOnError := make(chan struct{})
		var releaseOnce sync.Once
		release := func() {
			releaseOnce.Do(func() {
				close(releaseOnError)
			})
		}
		t.Cleanup(release)

		var errInCallback error
		var callbackDone atomic.Bool
		sentinel := errors.New("watcher failure")

		stop, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 10 * time.Millisecond,
			OnError: func(error) {
				errInCallback = p.WatchErr()
				callbackDone.Store(true)
				close(inOnError)
				<-releaseOnError
			},
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			stop()
			release()
			waitDone(t, p.Done())
		})

		require.NoError(t, p.WatchErr())

		readerDone := make(chan struct{})
		go func() {
			defer close(readerDone)
			for {
				_ = p.WatchErr()
				select {
				case <-p.Done():
					return
				default:
				}
			}
		}()

		iw.injectError(sentinel)
		select {
		case <-inOnError:
		case <-time.After(3 * time.Second):
			release()
			t.Fatal("timed out waiting for OnError")
		}

		require.True(t, callbackDone.Load())
		require.NoError(t, errInCallback)
		require.NoError(t, p.WatchErr())

		select {
		case <-p.Done():
			release()
			t.Fatal("Done closed before OnError returned")
		default:
		}

		release()
		waitDone(t, p.Done())
		waitDone(t, readerDone)

		finalErr := p.WatchErr()
		require.ErrorIs(t, finalErr, ErrWatchEnded)
		require.ErrorIs(t, finalErr, sentinel)
	})

	t.Run("link directory removed returns wrapped error after Done", func(t *testing.T) {
		t.Parallel()

		subDir := filepath.Join(t.TempDir(), "watched")
		require.NoError(t, os.MkdirAll(subDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(subDir, "app.yml"), []byte("a: 1\n"), 0o600))

		p := New()
		p.AddPath(subDir)
		require.NoError(t, p.Load())

		errCh := make(chan error, 4)
		stop, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 10 * time.Millisecond,
			OnError: func(watchErr error) {
				errCh <- watchErr
			},
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			stop()
			waitDone(t, p.Done())
		})

		require.NoError(t, os.RemoveAll(subDir))
		waitDone(t, p.Done())

		var onErr error
		select {
		case onErr = <-errCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for OnError")
		}

		watchErr := p.WatchErr()
		require.Error(t, watchErr)
		require.ErrorIs(t, watchErr, ErrWatchEnded)
		assert.Equal(t, fmt.Sprintf("config: watch ended: watch directory removed: %s", subDir), watchErr.Error())
		assert.Equal(t, onErr, watchErr)
	})

	t.Run("stop called inside fatal OnError retains WatchErr", func(t *testing.T) {
		t.Parallel()

		subDir := filepath.Join(t.TempDir(), "watched")
		require.NoError(t, os.MkdirAll(subDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(subDir, "app.yml"), []byte("a: 1\n"), 0o600))

		p := New()
		p.AddPath(subDir)
		require.NoError(t, p.Load())

		var stopMu sync.Mutex
		var stopFn func()
		errCh := make(chan error, 4)

		stop, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 10 * time.Millisecond,
			OnError: func(watchErr error) {
				stopMu.Lock()
				fn := stopFn
				stopMu.Unlock()
				if fn != nil {
					fn()
				}
				errCh <- watchErr
			},
		})
		require.NoError(t, err)
		stopMu.Lock()
		stopFn = stop
		stopMu.Unlock()
		t.Cleanup(func() {
			stop()
			waitDone(t, p.Done())
		})

		require.NoError(t, os.RemoveAll(subDir))
		waitDone(t, p.Done())

		var onErr error
		select {
		case onErr = <-errCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for OnError")
		}

		watchErr := p.WatchErr()
		require.ErrorIs(t, watchErr, ErrWatchEnded)
		assert.Equal(t, onErr, watchErr)
	})

	t.Run("non-overflow watcher error returns wrapped underlying error after Done", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))

		iw, err := newInjectableWatcher()
		require.NoError(t, err)

		p := New()
		p.AddPath(dir)
		p.newWatcher = func() (dirWatcher, error) {
			return iw, nil
		}
		require.NoError(t, p.Load())

		errCh := make(chan error, 4)
		stop, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 10 * time.Millisecond,
			OnError: func(watchErr error) {
				errCh <- watchErr
			},
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			stop()
			waitDone(t, p.Done())
		})

		sentinel := errors.New("boom")
		iw.injectError(sentinel)
		waitDone(t, p.Done())

		var onErr error
		select {
		case onErr = <-errCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for OnError")
		}

		watchErr := p.WatchErr()
		require.Error(t, watchErr)
		require.ErrorIs(t, watchErr, ErrWatchEnded)
		require.ErrorIs(t, watchErr, sentinel)
		assert.Equal(t, onErr, watchErr)
	})

	t.Run("unexpected events channel close returns watcher closed error after Done", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))

		iw, err := newInjectableWatcher()
		require.NoError(t, err)

		p := New()
		p.AddPath(dir)
		p.newWatcher = func() (dirWatcher, error) {
			return iw, nil
		}
		require.NoError(t, p.Load())

		errCh := make(chan error, 4)
		stop, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 10 * time.Millisecond,
			OnError: func(watchErr error) {
				errCh <- watchErr
			},
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			stop()
			waitDone(t, p.Done())
		})

		iw.closeEvents()
		waitDone(t, p.Done())

		var onErr error
		select {
		case onErr = <-errCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for OnError")
		}

		watchErr := p.WatchErr()
		require.Error(t, watchErr)
		require.ErrorIs(t, watchErr, ErrWatchEnded)
		assert.Contains(t, watchErr.Error(), "watcher closed")
		assert.Equal(t, onErr, watchErr)
	})

	t.Run("unexpected errors channel close returns watcher closed error after Done", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))

		iw, err := newInjectableWatcher()
		require.NoError(t, err)

		p := New()
		p.AddPath(dir)
		p.newWatcher = func() (dirWatcher, error) {
			return iw, nil
		}
		require.NoError(t, p.Load())

		errCh := make(chan error, 4)
		stop, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 10 * time.Millisecond,
			OnError: func(watchErr error) {
				errCh <- watchErr
			},
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			stop()
			waitDone(t, p.Done())
		})

		iw.closeErrors()
		waitDone(t, p.Done())

		var onErr error
		select {
		case onErr = <-errCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for OnError")
		}

		watchErr := p.WatchErr()
		require.Error(t, watchErr)
		require.ErrorIs(t, watchErr, ErrWatchEnded)
		assert.Contains(t, watchErr.Error(), "watcher closed")
		assert.Equal(t, onErr, watchErr)
	})

	t.Run("caller stop returns nil after Done", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))

		p := New()
		p.AddPath(dir)
		require.NoError(t, p.Load())

		var errCount atomic.Int64
		stop, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 10 * time.Millisecond,
			OnError: func(error) {
				errCount.Add(1)
			},
		})
		require.NoError(t, err)

		stop()
		waitDone(t, p.Done())
		require.NoError(t, p.WatchErr())
		assert.Equal(t, int64(0), errCount.Load())
	})

	t.Run("parent context cancel returns nil after Done", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))

		p := New()
		p.AddPath(dir)
		require.NoError(t, p.Load())

		ctx, cancel := context.WithCancel(context.Background())
		var errCount atomic.Int64
		stop, err := p.Watch(ctx, WatchOptions{
			Debounce: 10 * time.Millisecond,
			OnError: func(error) {
				errCount.Add(1)
			},
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			stop()
			waitDone(t, p.Done())
		})

		cancel()
		waitDone(t, p.Done())
		require.NoError(t, p.WatchErr())
		assert.Equal(t, int64(0), errCount.Load())
	})

	t.Run("stop during blocked OnError suppresses trailing fatal error", func(t *testing.T) {
		t.Parallel()
		is := assert.New(t)
		req := require.New(t)

		for range 20 {
			dir := t.TempDir()
			req.NoError(os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))

			iw, err := newInjectableWatcher()
			req.NoError(err)

			p := New()
			p.AddPath(dir)
			p.newWatcher = func() (dirWatcher, error) {
				return iw, nil
			}
			req.NoError(p.Load())

			enteredOnError := make(chan struct{})
			allowFinish := make(chan struct{})
			var releaseOnce sync.Once
			release := func() {
				releaseOnce.Do(func() {
					close(allowFinish)
				})
			}

			var errCalls atomic.Int64
			stop, err := p.Watch(context.Background(), WatchOptions{
				Debounce: 10 * time.Millisecond,
				OnError: func(error) {
					if errCalls.Add(1) == 1 {
						close(enteredOnError)
						<-allowFinish
					}
				},
			})
			req.NoError(err)

			iw.injectError(fsnotify.ErrEventOverflow)

			select {
			case <-enteredOnError:
			case <-time.After(3 * time.Second):
				release()
				stop()
				waitDone(t, p.Done())
				t.Fatal("timed out waiting for OnError")
			}

			stop()
			iw.injectError(errors.New("late fatal error"))
			release()
			waitDone(t, p.Done())

			is.Equal(int64(1), errCalls.Load())
			req.NoError(p.WatchErr())
		}
	})
}

func TestWatch_ErrorClassification(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("underlying watcher error")
	addFailErr := errors.New("target dir add failed")

	tests := []struct {
		name           string
		fatal          bool
		wantUnderlying error
		wantSubstr     string
		setup          func(t *testing.T) (*FileProvider, *injectableWatcher, func())
	}{
		{
			name:       "fatal link directory removed wraps ErrWatchEnded",
			fatal:      true,
			wantSubstr: "watch directory removed",
			setup: func(t *testing.T) (*FileProvider, *injectableWatcher, func()) {
				t.Helper()
				subDir := filepath.Join(t.TempDir(), "watched")
				require.NoError(t, os.MkdirAll(subDir, 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(subDir, "app.yml"), []byte("a: 1\n"), 0o600))
				p := New()
				p.AddPath(subDir)
				require.NoError(t, p.Load())
				return p, nil, func() {
					require.NoError(t, os.RemoveAll(subDir))
				}
			},
		},
		{
			name:           "fatal non-overflow watcher error wraps ErrWatchEnded and underlying error",
			fatal:          true,
			wantUnderlying: sentinel,
			setup: func(t *testing.T) (*FileProvider, *injectableWatcher, func()) {
				t.Helper()
				dir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))
				iw, err := newInjectableWatcher()
				require.NoError(t, err)
				p := New()
				p.AddPath(dir)
				p.newWatcher = func() (dirWatcher, error) { return iw, nil }
				require.NoError(t, p.Load())
				return p, iw, func() {
					iw.injectError(sentinel)
				}
			},
		},
		{
			name:       "fatal unexpected watcher close wraps ErrWatchEnded",
			fatal:      true,
			wantSubstr: "watcher closed",
			setup: func(t *testing.T) (*FileProvider, *injectableWatcher, func()) {
				t.Helper()
				dir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))
				iw, err := newInjectableWatcher()
				require.NoError(t, err)
				p := New()
				p.AddPath(dir)
				p.newWatcher = func() (dirWatcher, error) { return iw, nil }
				require.NoError(t, p.Load())
				return p, iw, func() {
					iw.closeEvents()
				}
			},
		},
		{
			name:  "non-fatal invalid YAML reload does not wrap ErrWatchEnded",
			fatal: false,
			setup: func(t *testing.T) (*FileProvider, *injectableWatcher, func()) {
				t.Helper()
				dir := t.TempDir()
				path := filepath.Join(dir, "app.yml")
				require.NoError(t, os.WriteFile(path, []byte("a: 1\n"), 0o600))
				p := New()
				p.AddPath(dir)
				require.NoError(t, p.Load())
				return p, nil, func() {
					require.NoError(t, os.WriteFile(path, []byte("a: [broken\n"), 0o600))
				}
			},
		},
		{
			name:  "non-fatal broken symlink resolve does not wrap ErrWatchEnded",
			fatal: false,
			setup: func(t *testing.T) (*FileProvider, *injectableWatcher, func()) {
				t.Helper()
				root := t.TempDir()
				linkDir := filepath.Join(root, "link")
				targetDir := filepath.Join(root, "target")
				require.NoError(t, os.MkdirAll(linkDir, 0o750))
				require.NoError(t, os.MkdirAll(targetDir, 0o750))
				targetFile := filepath.Join(targetDir, "app.yml")
				require.NoError(t, os.WriteFile(targetFile, []byte("a: 1\n"), 0o600))
				require.NoError(t, os.Symlink(targetFile, filepath.Join(linkDir, "app.yml")))
				p := New()
				p.AddPath(linkDir)
				require.NoError(t, p.Load())
				return p, nil, func() {
					require.NoError(t, os.Remove(targetFile))
					require.NoError(t, os.Remove(filepath.Join(linkDir, "app.yml")))
					require.NoError(t, os.Symlink(targetFile, filepath.Join(linkDir, "app.yml")))
				}
			},
		},
		{
			name:       "non-fatal separate target directory removed does not wrap ErrWatchEnded",
			fatal:      false,
			wantSubstr: "watch target directory removed",
			setup: func(t *testing.T) (*FileProvider, *injectableWatcher, func()) {
				t.Helper()
				root := t.TempDir()
				linkDir := filepath.Join(root, "link")
				targetDir := filepath.Join(root, "target")
				require.NoError(t, os.MkdirAll(linkDir, 0o750))
				require.NoError(t, os.MkdirAll(targetDir, 0o750))
				targetFile := filepath.Join(targetDir, "app.yml")
				require.NoError(t, os.WriteFile(targetFile, []byte("a: 1\n"), 0o600))
				require.NoError(t, os.Symlink(targetFile, filepath.Join(linkDir, "app.yml")))
				p := New()
				p.AddPath(linkDir)
				require.NoError(t, p.Load())
				return p, nil, func() {
					require.NoError(t, os.RemoveAll(targetDir))
				}
			},
		},
		{
			name:           "non-fatal event overflow does not wrap ErrWatchEnded",
			fatal:          false,
			wantUnderlying: fsnotify.ErrEventOverflow,
			setup: func(t *testing.T) (*FileProvider, *injectableWatcher, func()) {
				t.Helper()
				dir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))
				iw, err := newInjectableWatcher()
				require.NoError(t, err)
				p := New()
				p.AddPath(dir)
				p.newWatcher = func() (dirWatcher, error) { return iw, nil }
				require.NoError(t, p.Load())
				return p, iw, func() {
					iw.injectError(fsnotify.ErrEventOverflow)
				}
			},
		},
		{
			name:           "non-fatal target directory add failure does not wrap ErrWatchEnded",
			fatal:          false,
			wantUnderlying: addFailErr,
			setup: func(t *testing.T) (*FileProvider, *injectableWatcher, func()) {
				t.Helper()
				root := t.TempDir()
				linkDir := filepath.Join(root, "link")
				v1Dir := filepath.Join(root, "v1")
				v2Dir := filepath.Join(root, "v2")
				require.NoError(t, os.MkdirAll(linkDir, 0o750))
				require.NoError(t, os.MkdirAll(v1Dir, 0o750))
				require.NoError(t, os.MkdirAll(v2Dir, 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(v1Dir, "app.yml"), []byte("a: 1\n"), 0o600))
				v2File := filepath.Join(v2Dir, "app.yml")
				require.NoError(t, os.WriteFile(v2File, []byte("a: 2\n"), 0o600))
				linkPath := filepath.Join(linkDir, "app.yml")
				require.NoError(t, os.Symlink(filepath.Join(v1Dir, "app.yml"), linkPath))

				iw, err := newInjectableWatcher()
				require.NoError(t, err)
				iw.setAddError(v2Dir, addFailErr)

				p := New()
				p.AddPath(linkDir)
				p.newWatcher = func() (dirWatcher, error) { return iw, nil }
				require.NoError(t, p.Load())
				return p, iw, func() {
					tmpLink := filepath.Join(linkDir, "app.yml.tmp")
					require.NoError(t, os.Symlink(v2File, tmpLink))
					require.NoError(t, os.Rename(tmpLink, linkPath))
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			is := assert.New(t)
			req := require.New(t)

			p, _, trigger := tc.setup(t)

			errCh := make(chan error, 8)
			stop, err := p.Watch(context.Background(), WatchOptions{
				Debounce: 10 * time.Millisecond,
				OnError: func(watchErr error) {
					errCh <- watchErr
				},
			})
			req.NoError(err)
			t.Cleanup(func() {
				stop()
				waitDone(t, p.Done())
			})

			trigger()

			var gotErr error
			select {
			case gotErr = <-errCh:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for OnError")
			}

			if tc.wantUnderlying != nil {
				req.ErrorIs(gotErr, tc.wantUnderlying)
			}
			if tc.wantSubstr != "" {
				is.Contains(gotErr.Error(), tc.wantSubstr)
			}

			if tc.fatal {
				req.ErrorIs(gotErr, ErrWatchEnded)
				waitDone(t, p.Done())
				watchErr := p.WatchErr()
				req.ErrorIs(watchErr, ErrWatchEnded)
				is.Equal(gotErr, watchErr)
				return
			}

			is.NotErrorIs(gotErr, ErrWatchEnded)
			select {
			case <-p.Done():
				t.Fatal("watch terminated on non-fatal error")
			default:
			}
			req.NoError(p.WatchErr())

			stop()
			waitDone(t, p.Done())
			req.NoError(p.WatchErr())
		})
	}
}

func TestWatch_PreservesErrorAndLifecycleSemantics(t *testing.T) {
	t.Parallel()

	t.Run("non-fatal errors keep watching and allow recovery before clean stop", func(t *testing.T) {
		t.Parallel()
		is := assert.New(t)
		req := require.New(t)

		dir := t.TempDir()
		path := filepath.Join(dir, "app.yml")
		req.NoError(os.WriteFile(path, []byte("a: 1\n"), 0o600))

		iw, err := newInjectableWatcher()
		req.NoError(err)

		p := New()
		p.AddPath(dir)
		p.newWatcher = func() (dirWatcher, error) {
			return iw, nil
		}
		req.NoError(p.Load())

		errCh := make(chan error, 8)
		var errCount atomic.Int64
		stop, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 15 * time.Millisecond,
			OnError: func(watchErr error) {
				errCount.Add(1)
				errCh <- watchErr
			},
		})
		req.NoError(err)
		t.Cleanup(func() {
			stop()
			waitDone(t, p.Done())
		})

		req.NoError(os.WriteFile(path, []byte("a: [broken\n"), 0o600))

		var yamlErr error
		select {
		case yamlErr = <-errCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for invalid YAML error")
		}
		is.NotErrorIs(yamlErr, ErrWatchEnded)
		req.NoError(p.WatchErr())

		iw.injectError(fsnotify.ErrEventOverflow)

		var overflowErr error
		select {
		case overflowErr = <-errCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for overflow error")
		}
		req.ErrorIs(overflowErr, fsnotify.ErrEventOverflow)
		is.NotErrorIs(overflowErr, ErrWatchEnded)
		req.NoError(p.WatchErr())

		req.NoError(os.WriteFile(path, []byte("a: 2\n"), 0o600))
		select {
		case ok := <-p.NotifyChange():
			req.True(ok)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for recovery change event")
		}

		val, err := p.Get("a")
		req.NoError(err)
		is.Equal(2, val)
		is.Equal(int64(2), errCount.Load())

		stop()
		waitDone(t, p.Done())
		is.Equal(int64(2), errCount.Load())
		req.NoError(p.WatchErr())
	})

	t.Run("fatal termination invokes OnError once before closing Done and NotifyChange", func(t *testing.T) {
		t.Parallel()
		is := assert.New(t)
		req := require.New(t)

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("a: 1\n"), 0o600))

		iw, err := newInjectableWatcher()
		req.NoError(err)

		p := New()
		p.AddPath(dir)
		p.newWatcher = func() (dirWatcher, error) {
			return iw, nil
		}
		req.NoError(p.Load())

		var errCount atomic.Int64
		errCh := make(chan error, 4)
		stop, err := p.Watch(context.Background(), WatchOptions{
			Debounce: 15 * time.Millisecond,
			OnError: func(watchErr error) {
				errCount.Add(1)
				errCh <- watchErr
			},
		})
		req.NoError(err)
		t.Cleanup(func() {
			stop()
			waitDone(t, p.Done())
		})

		sentinel := errors.New("fatal watcher failure")
		iw.injectError(sentinel)
		waitDone(t, p.Done())

		is.Equal(int64(1), errCount.Load())
		var gotErr error
		select {
		case gotErr = <-errCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for fatal OnError")
		}
		req.ErrorIs(gotErr, ErrWatchEnded)
		req.ErrorIs(gotErr, sentinel)
		is.Equal(gotErr, p.WatchErr())

		select {
		case _, ok := <-p.NotifyChange():
			is.False(ok)
		default:
			t.Fatal("NotifyChange was not closed after Done closed")
		}
	})
}

type strictPositiveInt int

func (v *strictPositiveInt) UnmarshalYAML(node *yaml.Node) error {
	var n int
	if err := node.Decode(&n); err != nil {
		return err
	}
	if n <= 0 {
		return fmt.Errorf("line %d: value must be positive, got %d", node.Line, n)
	}
	*v = strictPositiveInt(n)
	return nil
}

type strictInlineSettings struct {
	Tune int `yaml:"tune"`
}

type strictNestedConfig struct {
	Host string `yaml:"host"`
	Size int    `yaml:"size"`
}

type strictDecodeConfig struct {
	Name    string               `yaml:"name"`
	Port    int                  `yaml:"port"`
	Enabled bool                 `yaml:"enabled"`
	Tags    []string             `yaml:"tags"`
	Count   strictPositiveInt    `yaml:"count"`
	Inline  strictInlineSettings `yaml:",inline"`
	Nested  *strictNestedConfig  `yaml:"nested"`
}

func TestFileProvider_DecodeStrict(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		configType  ConfigType
		content     string
		want        strictDecodeConfig
		wantErr     bool
		wantContain []string
	}{
		{
			name:       "valid yaml with tags, nested struct, and inline",
			configType: ConfigTypeYAML,
			content: `
name: svc
port: 8080
enabled: true
tags:
  - alpha
  - beta
count: 3
tune: 9
nested:
  host: 127.0.0.1
  size: 4
`,
			want: strictDecodeConfig{
				Name:    "svc",
				Port:    8080,
				Enabled: true,
				Tags:    []string{"alpha", "beta"},
				Count:   3,
				Inline:  strictInlineSettings{Tune: 9},
				Nested:  &strictNestedConfig{Host: "127.0.0.1", Size: 4},
			},
		},
		{
			name:       "valid json with ConfigTypeJSON",
			configType: ConfigTypeJSON,
			content:    `{"name":"svc","port":8080,"enabled":true,"tags":["a","b"],"count":5,"tune":11,"nested":{"host":"localhost","size":2}}`,
			want: strictDecodeConfig{
				Name:    "svc",
				Port:    8080,
				Enabled: true,
				Tags:    []string{"a", "b"},
				Count:   5,
				Inline:  strictInlineSettings{Tune: 11},
				Nested:  &strictNestedConfig{Host: "localhost", Size: 2},
			},
		},
		{
			name:       "valid json with ConfigTypeYAML",
			configType: ConfigTypeYAML,
			content:    `{"name":"svc","port":9090,"count":2,"tune":7}`,
			want: strictDecodeConfig{
				Name:   "svc",
				Port:   9090,
				Count:  2,
				Inline: strictInlineSettings{Tune: 7},
			},
		},
		{
			name:        "unknown top-level key rejected with line",
			configType:  ConfigTypeYAML,
			content:     "name: svc\nunknown_key: 1\n",
			wantErr:     true,
			wantContain: []string{"line 2", "unknown_key"},
		},
		{
			name:        "unknown nested key rejected with line",
			configType:  ConfigTypeYAML,
			content:     "nested:\n  host: localhost\n  extra: 1\n",
			wantErr:     true,
			wantContain: []string{"line 3", "extra"},
		},
		{
			name:        "unknown json key rejected with line",
			configType:  ConfigTypeJSON,
			content:     "{\"name\":\"svc\",\"bogus\":1}",
			wantErr:     true,
			wantContain: []string{"line 1", "bogus"},
		},
		{
			name:        "string for int rejected with line",
			configType:  ConfigTypeYAML,
			content:     "name: svc\nport: \"5\"\n",
			wantErr:     true,
			wantContain: []string{"line 2", "into int"},
		},
		{
			name:        "float for int rejected with line",
			configType:  ConfigTypeYAML,
			content:     "port: 2.5\n",
			wantErr:     true,
			wantContain: []string{"line 1", "into int"},
		},
		{
			name:        "string for bool rejected with line",
			configType:  ConfigTypeYAML,
			content:     "enabled: \"true\"\n",
			wantErr:     true,
			wantContain: []string{"line 1", "into bool"},
		},
		{
			name:        "scalar for slice rejected with line",
			configType:  ConfigTypeYAML,
			content:     "tags: single\n",
			wantErr:     true,
			wantContain: []string{"line 1", "into []string"},
		},
		{
			name:        "sequence for string rejected with line",
			configType:  ConfigTypeYAML,
			content:     "name: [123]\n",
			wantErr:     true,
			wantContain: []string{"line 1", "into string"},
		},
		{
			name:       "custom UnmarshalYAML accepts positive value",
			configType: ConfigTypeYAML,
			content:    "count: 7\n",
			want: strictDecodeConfig{
				Count: 7,
			},
		},
		{
			name:        "custom UnmarshalYAML rejects non-positive with line",
			configType:  ConfigTypeYAML,
			content:     "name: ok\ncount: 0\n",
			wantErr:     true,
			wantContain: []string{"line 2", "value must be positive"},
		},
		{
			name:        "custom UnmarshalYAML rejects wrong scalar type",
			configType:  ConfigTypeYAML,
			content:     "name: ok\ncount: \"5\"\n",
			wantErr:     true,
			wantContain: []string{"line 2", "into int"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := New()
			p.SetConfigType(tt.configType)
			require.NoError(t, p.LoadContent(tt.content))

			var got strictDecodeConfig
			err := p.DecodeStrict(&got)
			if tt.wantErr {
				require.Error(t, err)
				for _, substr := range tt.wantContain {
					assert.Contains(t, err.Error(), substr)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("failed reload preserves last valid content for DecodeStrict", func(t *testing.T) {
		t.Parallel()

		p := New()
		require.NoError(t, p.LoadContent("name: v1\nport: 8080\n"))
		require.Error(t, p.LoadContent("port: [broken\n"))

		var got strictDecodeConfig
		require.NoError(t, p.DecodeStrict(&got))
		assert.Equal(t, "v1", got.Name)
		assert.Equal(t, 8080, got.Port)
	})
}

func TestFileProvider_DecodeStrict_YAMLNode(t *testing.T) {
	t.Parallel()

	t.Run("mapping document exposes stated top-level keys in order", func(t *testing.T) {
		t.Parallel()

		p := New()
		require.NoError(t, p.LoadContent("port: 0\nname: svc\ntune: 3\n"))

		var doc yaml.Node
		require.NoError(t, p.DecodeStrict(&doc))
		require.Equal(t, yaml.DocumentNode, doc.Kind)
		require.Len(t, doc.Content, 1)
		mapping := doc.Content[0]
		require.Equal(t, yaml.MappingNode, mapping.Kind)

		var keys []string
		for i := 0; i < len(mapping.Content); i += 2 {
			keys = append(keys, mapping.Content[i].Value)
		}
		assert.Equal(t, []string{"port", "name", "tune"}, keys)
	})

	nonMappings := []struct {
		name    string
		content string
	}{
		{name: "null document", content: "null\n"},
		{name: "tilde null document", content: "~\n"},
	}

	for _, tt := range nonMappings {
		t.Run(tt.name+" is not a mapping", func(t *testing.T) {
			t.Parallel()

			p := New()
			require.NoError(t, p.LoadContent(tt.content))

			var doc yaml.Node
			require.NoError(t, p.DecodeStrict(&doc))
			require.Equal(t, yaml.DocumentNode, doc.Kind)
			require.Len(t, doc.Content, 1)
			assert.NotEqual(t, yaml.MappingNode, doc.Content[0].Kind)
		})
	}

	t.Run("empty content leaves yaml.Node untouched", func(t *testing.T) {
		t.Parallel()

		p := New()
		require.NoError(t, p.LoadContent(""))

		var doc yaml.Node
		require.NoError(t, p.DecodeStrict(&doc))
		assert.Empty(t, doc.Content)
		assert.Equal(t, yaml.Kind(0), doc.Kind)
	})
}

func TestFileProvider_DecodeStrict_EmptyAndNotLoaded(t *testing.T) {
	t.Parallel()

	t.Run("unloaded provider returns ErrNotLoaded without panic", func(t *testing.T) {
		t.Parallel()

		p := New()
		got := strictDecodeConfig{Name: "keep", Port: 7070}
		err := p.DecodeStrict(&got)
		require.Error(t, err)
		require.ErrorIs(t, err, ErrNotLoaded)
		assert.Equal(t, strictDecodeConfig{Name: "keep", Port: 7070}, got)
	})

	t.Run("failed Load keeps provider unloaded and returns ErrNotLoaded", func(t *testing.T) {
		t.Parallel()

		p := New()
		p.AddPath(t.TempDir())
		require.Error(t, p.Load())

		got := strictDecodeConfig{Name: "keep", Port: 7070}
		err := p.DecodeStrict(&got)
		require.ErrorIs(t, err, ErrNotLoaded)
		assert.Equal(t, strictDecodeConfig{Name: "keep", Port: 7070}, got)
	})

	t.Run("failed LoadContent keeps provider unloaded and returns ErrNotLoaded", func(t *testing.T) {
		t.Parallel()

		p := New()
		require.Error(t, p.LoadContent("port: [broken\n"))

		var got strictDecodeConfig
		err := p.DecodeStrict(&got)
		require.ErrorIs(t, err, ErrNotLoaded)
	})

	t.Run("empty LoadContent returns nil and preserves target", func(t *testing.T) {
		t.Parallel()

		p := New()
		require.NoError(t, p.LoadContent(""))

		got := strictDecodeConfig{Name: "default", Port: 8080}
		require.NoError(t, p.DecodeStrict(&got))
		assert.Equal(t, strictDecodeConfig{Name: "default", Port: 8080}, got)
	})

	t.Run("empty file via Load returns nil and preserves target", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte(""), 0o600))

		p := New()
		p.AddPath(dir)
		require.NoError(t, p.Load())

		got := strictDecodeConfig{Name: "default", Port: 8080}
		require.NoError(t, p.DecodeStrict(&got))
		assert.Equal(t, strictDecodeConfig{Name: "default", Port: 8080}, got)
	})

	t.Run("whitespace and comment-only file via Load returns nil and preserves target", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "app.yml"), []byte("   \n# comment only\n"), 0o600))

		p := New()
		p.AddPath(dir)
		require.NoError(t, p.Load())

		got := strictDecodeConfig{Name: "default", Port: 8080}
		require.NoError(t, p.DecodeStrict(&got))
		assert.Equal(t, strictDecodeConfig{Name: "default", Port: 8080}, got)
	})

	invalidTargets := []struct {
		name    string
		content string
		target  func() any
	}{
		{
			name:    "untyped nil target on non-empty content",
			content: "port: 8080\n",
			target:  func() any { return nil },
		},
		{
			name:    "untyped nil target on empty content",
			content: "",
			target:  func() any { return nil },
		},
		{
			name:    "typed nil pointer target on non-empty content",
			content: "port: 8080\n",
			target: func() any {
				var cfg *strictDecodeConfig
				return cfg
			},
		},
		{
			name:    "typed nil yaml.Node pointer target on non-empty content",
			content: "port: 8080\n",
			target: func() any {
				var doc *yaml.Node
				return doc
			},
		},
		{
			name:    "typed nil pointer target on empty content",
			content: "",
			target: func() any {
				var cfg *strictDecodeConfig
				return cfg
			},
		},
		{
			name:    "non-pointer struct target on non-empty content",
			content: "port: 8080\n",
			target:  func() any { return strictDecodeConfig{} },
		},
		{
			name:    "non-pointer struct target on empty content",
			content: "",
			target:  func() any { return strictDecodeConfig{} },
		},
	}

	for _, tt := range invalidTargets {
		t.Run(tt.name+" returns error without panic", func(t *testing.T) {
			t.Parallel()

			p := New()
			require.NoError(t, p.LoadContent(tt.content))

			err := p.DecodeStrict(tt.target())
			require.ErrorContains(t, err, "non-nil pointer")
		})
	}

	t.Run("nil receiver returns ErrNotLoaded without panic", func(t *testing.T) {
		t.Parallel()

		var p *FileProvider
		var got strictDecodeConfig
		err := p.DecodeStrict(&got)
		require.ErrorIs(t, err, ErrNotLoaded)
	})
}

func TestFileProvider_DecodeStrict_WithWatch(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("name: v1\nport: 8080\ntune: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	var cfg strictDecodeConfig
	require.NoError(t, p.DecodeStrict(&cfg))
	assert.Equal(t, "v1", cfg.Name)
	assert.Equal(t, 8080, cfg.Port)
	assert.Equal(t, 1, cfg.Inline.Tune)

	errCh := make(chan error, 4)
	stopWatch, err := p.Watch(context.Background(), WatchOptions{
		Debounce: 20 * time.Millisecond,
		OnError: func(watchErr error) {
			errCh <- watchErr
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopWatch()
		waitDone(t, p.Done())
	})

	tmpPath := filepath.Join(dir, "app.yml.tmp")
	require.NoError(t, os.WriteFile(tmpPath, []byte("name: v2\nport: 9090\ntune: 2\n"), 0o600))
	require.NoError(t, os.Rename(tmpPath, path))

	select {
	case <-p.NotifyChange():
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watch reload notification")
	}

	var updated strictDecodeConfig
	require.NoError(t, p.DecodeStrict(&updated))
	assert.Equal(t, "v2", updated.Name)
	assert.Equal(t, 9090, updated.Port)
	assert.Equal(t, 2, updated.Inline.Tune)

	require.NoError(t, os.WriteFile(tmpPath, []byte("port: [broken\n"), 0o600))
	require.NoError(t, os.Rename(tmpPath, path))

	select {
	case watchErr := <-errCh:
		require.Error(t, watchErr)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for invalid YAML watch error")
	}

	var preserved strictDecodeConfig
	require.NoError(t, p.DecodeStrict(&preserved))
	assert.Equal(t, "v2", preserved.Name)
	assert.Equal(t, 9090, preserved.Port)
}

func TestFileProvider_ConcurrentWatchAndDecodeStrict(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "app.yml")
	require.NoError(t, os.WriteFile(path, []byte("name: v0\nport: 1\ncount: 1\n"), 0o600))

	p := New()
	p.AddPath(dir)
	require.NoError(t, p.Load())

	stopWatch, err := p.Watch(context.Background(), WatchOptions{Debounce: 5 * time.Millisecond})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopWatch()
		waitDone(t, p.Done())
	})

	const rounds = 100
	stopCh := make(chan struct{})
	var readersWg sync.WaitGroup
	var writersWg sync.WaitGroup
	var torn atomic.Bool

	for i := 0; i < 2; i++ {
		readersWg.Add(1)
		go func() {
			defer readersWg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					_ = p.Load()
				}
			}
		}()
	}

	for i := 0; i < 4; i++ {
		readersWg.Add(1)
		go func() {
			defer readersWg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					var cfg strictDecodeConfig
					if decErr := p.DecodeStrict(&cfg); decErr == nil {
						if cfg.Port != int(cfg.Count) || cfg.Name != fmt.Sprintf("v%d", cfg.Port-1) {
							torn.Store(true)
						}
					}
					_ = p.Content()
				}
			}
		}()
	}

	writersWg.Add(1)
	go func() {
		defer writersWg.Done()
		tmpPath := filepath.Join(dir, "app.yml.tmp")
		for i := 1; i <= rounds; i++ {
			var body string
			if i%10 == 0 && i < rounds {
				body = "port: [broken\n"
			} else {
				body = fmt.Sprintf("name: v%d\nport: %d\ncount: %d\n", i, i+1, i+1)
			}
			_ = os.WriteFile(tmpPath, []byte(body), 0o600)
			_ = os.Rename(tmpPath, path)
		}
		close(stopCh)
	}()

	writersWg.Wait()
	readersWg.Wait()

	assert.False(t, torn.Load())
	require.NoError(t, p.Load())

	var final strictDecodeConfig
	require.NoError(t, p.DecodeStrict(&final))
	assert.Equal(t, fmt.Sprintf("v%d", rounds), final.Name)
	assert.Equal(t, rounds+1, final.Port)
	assert.Equal(t, strictPositiveInt(rounds+1), final.Count)
}

func TestFileProvider_DecodeStrict_PreservesState(t *testing.T) {
	t.Parallel()

	p := New()
	raw := "name: svc\nport: 8080\n"
	require.NoError(t, p.LoadContent(raw))

	beforeContent := p.Content()
	beforePort, err := p.Get("port")
	require.NoError(t, err)

	var okCfg strictDecodeConfig
	require.NoError(t, p.DecodeStrict(&okCfg))
	assert.Equal(t, "svc", okCfg.Name)
	assert.Equal(t, 8080, okCfg.Port)

	var failCfg struct {
		Port string `yaml:"port"`
	}
	require.Error(t, p.DecodeStrict(&failCfg))

	assert.Equal(t, beforeContent, p.Content())
	afterPort, err := p.Get("port")
	require.NoError(t, err)
	assert.Equal(t, beforePort, afterPort)

	emptyProvider := New()
	require.NoError(t, emptyProvider.LoadContent(""))
	kept := strictDecodeConfig{Name: "kept", Port: 1234}
	require.NoError(t, emptyProvider.DecodeStrict(&kept))
	assert.Equal(t, strictDecodeConfig{Name: "kept", Port: 1234}, kept)

	root, err := emptyProvider.Get("")
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{}, root)
	assert.Equal(t, "", emptyProvider.Content())
}
