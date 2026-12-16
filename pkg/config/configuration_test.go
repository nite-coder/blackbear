package config_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nite-coder/blackbear/pkg/config"
	"github.com/nite-coder/blackbear/pkg/config/provider/env"
	"github.com/nite-coder/blackbear/pkg/config/provider/file"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

var (
	yamlContent = `
env: "test"
app:
  id: blackbear
  timeout: 60s

money: 123.42

logs:
  - name: clog
    type: console
    min_level: debug
    timeout: 5s
  - name: graylog
    type: gelf
    min_level: info
    timeout: 5s

datasource:
  - name1
  - name2
  - name3

metric: [0, 1, 2.5, 25]
currency: ["btc", "usdt", "usd"]
users:
  - 1
  - 2
  - 3

web:
  port: 10080
  ping: true

book:
  book1: john
  book2: angela

entryPoint:
  web:
    address: ":80"
    reusePort: true
  internal:
    address: ":8080"
    reusePort: true
`
)

type LogItem struct {
	Name     string
	Type     string
	MinLevel string        `yaml:"min_level" mapstructure:"min_level"`
	Timeout  time.Duration `yaml:"timeout" mapstructure:"timeout"`
}

type Web struct {
	Port int
	Ping bool
}

type Root struct {
	Env        string
	Web        Web
	Datasource []string  `yaml:"datasource"`
	Logs       []LogItem `yaml:"logs"`
}

func TestNoProvider(t *testing.T) {
	config.RemoveAllPrividers()

	_, err := config.String("hello")
	require.True(t, errors.Is(err, config.ErrKeyNotFound))

	count, _ := config.Int("app.wokrer_count", 5)
	assert.Equal(t, 5, count)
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

func TestAddProviders(t *testing.T) {
	cleanupProviders(t)
	config.RemoveAllPrividers()

	envProvider := env.New()
	config.AddProvider(envProvider)

	fileProvder := file.New()
	err := fileProvder.LoadContent(yamlContent)
	require.NoError(t, err)
	config.AddProvider(fileProvder)

	err = os.Setenv("ENV", "first")
	if err != nil {
		panic(err)
	}

	env, _ := config.String("env")
	assert.Equal(t, "first", env)

	appID, _ := config.String("app.id")
	assert.Equal(t, "blackbear", appID)

	err = os.Unsetenv("ENV")
	if err != nil {
		panic(err)
	}
}

func TestConverterType(t *testing.T) {
	cleanupProviders(t)
	config.RemoveAllPrividers()

	fileProvder := file.New()
	err := fileProvder.LoadContent(yamlContent)
	require.NoError(t, err)
	config.AddProvider(fileProvder)

	val, err := config.String("app.id")
	require.NoError(t, err)
	assert.Equal(t, "blackbear", val)

	intVal, err := config.Int("web.port")
	assert.NoError(t, err)
	assert.Equal(t, 10080, intVal)

	int32Result, err := config.Int32("web.port")
	assert.NoError(t, err)
	assert.Equal(t, int32(10080), int32Result)

	int64Val, err := config.Int64("web.port")
	assert.NoError(t, err)
	assert.Equal(t, int64(10080), int64Val)

	boolVal, err := config.Bool("web.ping")
	assert.NoError(t, err)
	assert.Equal(t, true, boolVal)

	float32Val, err := config.Float32("money")
	assert.NoError(t, err)
	assert.Equal(t, float32(123.42), float32Val)

	float64Val, err := config.Float64("money")
	assert.NoError(t, err)
	assert.Equal(t, 123.42, float64Val)

	defaultValue := "default value"
	val, err = config.String("logs.Hello", defaultValue)
	assert.NoError(t, err)
	assert.Equal(t, defaultValue, val)

	timeout, _ := config.Duration("app.timeout", 180*time.Second)
	assert.Equal(t, time.Duration(60*time.Second), timeout)

	// string to map
	bookMap, err := config.StringMap("book")
	assert.NoError(t, err)
	assert.Equal(t, "angela", bookMap["book2"])

	bookMapString, err := config.StringMapString("book")
	assert.NoError(t, err)
	assert.Equal(t, "angela", bookMapString["book2"])

	stringSlice, err := config.StringSlice("currency")
	assert.NoError(t, err)
	assert.Len(t, stringSlice, 3)
	assert.Equal(t, stringSlice[2], "usd")

	defaultStringSlice := []string{"usdt"}
	stringSlice, err = config.StringSlice("currency1", defaultStringSlice)
	assert.NoError(t, err)
	assert.Len(t, stringSlice, 1)
	assert.Equal(t, stringSlice[0], "usdt")

	intSlice, err := config.IntSlice("users")
	assert.NoError(t, err)
	assert.Len(t, intSlice, int(3))
	assert.Equal(t, int(3), intSlice[2])

	defaultIntSlice := []int{100}
	intSlice, err = config.IntSlice("users1", defaultIntSlice)
	assert.NoError(t, err)
	assert.Len(t, intSlice, 1)
	assert.Equal(t, intSlice[0], 100)

	float64Slice, err := config.Float64Slice("metric")
	assert.NoError(t, err)
	assert.Len(t, float64Slice, int(4))
	assert.Equal(t, float64(2.5), float64Slice[2])

	defaultFloat64Slice := []float64{99.87}
	float64Slice, err = config.Float64Slice("metric1", defaultFloat64Slice)
	assert.NoError(t, err)
	assert.Len(t, float64Slice, 1)
	assert.Equal(t, float64Slice[0], float64(99.87))
}

func TestScan(t *testing.T) {
	cleanupProviders(t)
	config.RemoveAllPrividers()

	fileProvder := file.New()
	err := fileProvder.LoadContent(yamlContent)
	require.NoError(t, err)
	config.AddProvider(fileProvder)

	logSetting := []LogItem{}

	err = config.Scan("logs", &logSetting)
	require.NoError(t, err)
	assert.Equal(t, "clog", logSetting[0].Name)
	assert.Equal(t, float64(5), logSetting[0].Timeout.Seconds())

	data := []string{}
	err = config.Scan("datasource", &data)
	require.NoError(t, err)
	assert.Equal(t, 3, len(data))
	assert.Equal(t, "name2", data[1])

	env := ""
	err = config.Scan("env", &env)
	require.NoError(t, err)
	assert.Equal(t, "test", env)

	web := Web{}
	err = config.Scan("web", &web)
	require.NoError(t, err)
	assert.Equal(t, 10080, web.Port)
	assert.Equal(t, true, web.Ping)

	root := Root{}
	err = config.Scan("", &root)
	require.NoError(t, err)
	assert.Equal(t, 10080, root.Web.Port)
	assert.Equal(t, true, root.Web.Ping)
	assert.Equal(t, "test", root.Env)
	assert.Equal(t, "clog", root.Logs[0].Name)
	assert.Equal(t, "console", root.Logs[0].Type)
	assert.Equal(t, "debug", root.Logs[0].MinLevel)
	assert.Equal(t, "name1", root.Datasource[0])
}

func TestScan_InvalidTargetReturnsError(t *testing.T) {
	cleanupProviders(t)
	config.RemoveAllPrividers()

	fileProvider := file.New()
	require.NoError(t, fileProvider.LoadContent("web:\n  port: 10080\n"))
	config.AddProvider(fileProvider)

	var notPtr Web
	err := config.Scan("web", notPtr)
	require.Error(t, err)
}

type strictSmall struct {
	A int `mapstructure:"a"`
}

type strictNested struct {
	Web Web `mapstructure:"web"`
}

type stubProvider struct {
	ch chan bool
	mu sync.RWMutex
	m  map[string]interface{}
}

func newStubProvider(m map[string]interface{}) *stubProvider {
	return &stubProvider{
		ch: make(chan bool, 1),
		m:  m,
	}
}

func (s *stubProvider) NotifyChange() chan bool {
	return s.ch
}

func (s *stubProvider) Get(key string) (interface{}, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if key == "" {
		return s.m, nil
	}

	val, ok := s.m[key]
	if !ok {
		return nil, config.ErrKeyNotFound
	}
	return val, nil
}

func (s *stubProvider) set(m map[string]interface{}) {
	s.mu.Lock()
	s.m = m
	s.mu.Unlock()
}

func TestScanStrict_RejectsUnknownKeys(t *testing.T) {
	cleanupProviders(t)

	tests := []struct {
		name        string
		yaml        string
		key         string
		target      func() interface{}
		wantErr     bool
		wantContain string
	}{
		{
			name: "top-level unknown key returns error with key name",
			yaml: "x:\n  a: 1\n  typo: 2\n",
			key:  "x",
			target: func() interface{} {
				return &strictSmall{}
			},
			wantErr:     true,
			wantContain: "typo",
		},
		{
			name: "nested unknown key returns error with key name",
			yaml: "root:\n  web:\n    port: 8080\n    extra_field: true\n",
			key:  "root",
			target: func() interface{} {
				return &strictNested{}
			},
			wantErr:     true,
			wantContain: "extra_field",
		},
		{
			name: "valid keys succeed",
			yaml: "x:\n  a: 42\n",
			key:  "x",
			target: func() interface{} {
				return &strictSmall{}
			},
			wantErr: false,
		},
		{
			name: "missing key returns ErrKeyNotFound",
			yaml: "x:\n  a: 1\n",
			key:  "missing",
			target: func() interface{} {
				return &strictSmall{}
			},
			wantErr:     true,
			wantContain: config.ErrKeyNotFound.Error(),
		},
		{
			name: "non-pointer target returns decoder error without panic",
			yaml: "x:\n  a: 1\n",
			key:  "x",
			target: func() interface{} {
				return strictSmall{}
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config.RemoveAllPrividers()

			fp := file.New()
			require.NoError(t, fp.LoadContent(tt.yaml))
			config.AddProvider(fp)

			err := config.ScanStrict(tt.key, tt.target())
			if tt.wantErr {
				require.Error(t, err)
				if tt.wantContain != "" {
					assert.Contains(t, err.Error(), tt.wantContain)
				}
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestAddProviderWithContext_StopAndRemoveAll(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	var count atomic.Int64
	changed := make(chan struct{}, 4)
	config.OnChangedEvent(func() error {
		count.Add(1)
		changed <- struct{}{}
		return nil
	})
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})

	envStop, envDone := config.AddProviderWithContext(context.Background(), env.New())
	waitDone(t, envDone)
	envStop()

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	stop, done := config.AddProviderWithContext(context.Background(), stub)

	stub.ch <- true
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for change event")
	}
	assert.Equal(t, int64(1), count.Load())

	stop()
	waitDone(t, done)

	for i := 0; i < 100; i++ {
		select {
		case stub.ch <- true:
		default:
		}
	}
	assert.Equal(t, int64(1), count.Load())
}

func TestAddProviderWithContext_ParentContextCancelStops(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	var count atomic.Int64
	changed := make(chan struct{}, 4)
	config.OnChangedEvent(func() error {
		count.Add(1)
		changed <- struct{}{}
		return nil
	})
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})

	ctx, cancel := context.WithCancel(context.Background())
	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	_, done := config.AddProviderWithContext(ctx, stub)

	stub.ch <- true
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for change event")
	}
	assert.Equal(t, int64(1), count.Load())

	cancel()
	waitDone(t, done)

	for i := 0; i < 100; i++ {
		select {
		case stub.ch <- true:
		default:
		}
	}
	assert.Equal(t, int64(1), count.Load())
}

func TestAddProviderWithContext_StopWhileCallbackBlockedReturnsImmediatelyAndSkipsQueuedEvents(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	for round := 0; round < 20; round++ {
		enteredCallback := make(chan struct{})
		allowFinish := make(chan struct{})
		var releaseOnce sync.Once
		release := func() {
			releaseOnce.Do(func() {
				close(allowFinish)
			})
		}
		t.Cleanup(release)

		var calls atomic.Int64
		config.OnChangedEvent(func() error {
			if calls.Add(1) == 1 {
				close(enteredCallback)
				<-allowFinish
			}
			return nil
		})

		stub := &stubProvider{ch: make(chan bool, 100), m: map[string]interface{}{"k": "v1"}}
		stop, done := config.AddProviderWithContext(context.Background(), stub)

		stub.ch <- true
		select {
		case <-enteredCallback:
		case <-time.After(2 * time.Second):
			release()
			t.Fatal("timed out waiting for callback entry")
		}

		for i := 0; i < 100; i++ {
			stub.ch <- true
		}

		stopReturned := make(chan struct{})
		go func() {
			stop()
			close(stopReturned)
		}()
		select {
		case <-stopReturned:
		case <-time.After(2 * time.Second):
			release()
			t.Fatal("stop blocked on running callback")
		}

		select {
		case <-done:
			release()
			t.Fatal("done closed while running callback was still blocked")
		default:
		}

		release()
		waitDone(t, done)
		assert.Equal(t, int64(1), calls.Load())
	}

	config.OnChangedEvent(nil)
}

func TestAddProviderWithContext_AtMostOneCallbackStartsAfterStop(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})

	// Part A: blocked initial callback holds forward before stop(), then 100 events are queued
	// after stop() returns before releasing forward to select.
	for round := 0; round < 30; round++ {
		enteredCallback := make(chan struct{})
		allowFinish := make(chan struct{})
		var releaseOnce sync.Once
		release := func() {
			releaseOnce.Do(func() {
				close(allowFinish)
			})
		}
		t.Cleanup(release)

		var stopped atomic.Bool
		var afterStopStarted atomic.Int64

		config.OnChangedEvent(func() error {
			if stopped.Load() {
				afterStopStarted.Add(1)
				return nil
			}
			select {
			case <-enteredCallback:
			default:
				close(enteredCallback)
				<-allowFinish
			}
			return nil
		})

		stub := &stubProvider{ch: make(chan bool, 128), m: map[string]interface{}{"k": "v1"}}
		stop, done := config.AddProviderWithContext(context.Background(), stub)

		stub.ch <- true
		select {
		case <-enteredCallback:
		case <-time.After(2 * time.Second):
			release()
			t.Fatal("timed out waiting for initial callback entry")
		}

		stop()
		stopped.Store(true)

		for i := 0; i < 100; i++ {
			stub.ch <- true
		}

		release()
		waitDone(t, done)

		atDone := afterStopStarted.Load()
		assert.LessOrEqual(t, atDone, int64(1))
		assert.Equal(t, atDone, afterStopStarted.Load())
	}

	// Part B: unblocked forward racing with stop(), then 100 events sent after stop() returns.
	for round := 0; round < 30; round++ {
		var stopped atomic.Bool
		var afterStopStarted atomic.Int64
		var totalStarted atomic.Int64

		config.OnChangedEvent(func() error {
			totalStarted.Add(1)
			if stopped.Load() {
				afterStopStarted.Add(1)
			}
			return nil
		})

		stub := &stubProvider{ch: make(chan bool, 128), m: map[string]interface{}{"k": "v1"}}
		stop, done := config.AddProviderWithContext(context.Background(), stub)

		stub.ch <- true
		stop()
		stopped.Store(true)

		for i := 0; i < 100; i++ {
			stub.ch <- true
		}

		waitDone(t, done)
		atDone := afterStopStarted.Load()
		totalAtDone := totalStarted.Load()
		assert.LessOrEqual(t, atDone, int64(1))

		select {
		case stub.ch <- true:
		default:
		}
		assert.Equal(t, atDone, afterStopStarted.Load())
		assert.Equal(t, totalAtDone, totalStarted.Load())
	}
}

func TestRemoveAllProviders_InsideCallbackDoesNotDeadlock(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	removeReturned := make(chan struct{})
	allowReturn := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(allowReturn)
		})
	}
	t.Cleanup(release)
	var calls atomic.Int64

	config.OnChangedEvent(func() error {
		calls.Add(1)
		config.RemoveAllPrividers()
		close(removeReturned)
		<-allowReturn
		return nil
	})
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})

	config.AddProvider(stub)
	stub.ch <- true

	select {
	case <-removeReturned:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("RemoveAllPrividers inside OnChangedEvent deadlocked")
	}
	release()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, config.WaitProviders(ctx))

	for i := 0; i < 100; i++ {
		select {
		case stub.ch <- true:
		default:
		}
	}
	assert.Equal(t, int64(1), calls.Load())
}

func recurseFrames(depth int, fn func()) int {
	if depth <= 0 {
		fn()
		return 1
	}
	return recurseFrames(depth-1, fn) + 1
}

func TestRemoveAllProviders_InsideDeepRecursiveCallback(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	removeReturned := make(chan struct{})
	allowReturn := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(allowReturn)
		})
	}
	t.Cleanup(release)

	config.OnChangedEvent(func() error {
		recurseFrames(100, func() {
			config.RemoveAllPrividers()
		})
		close(removeReturned)
		<-allowReturn
		return nil
	})
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})

	config.AddProvider(stub)
	stub.ch <- true

	select {
	case <-removeReturned:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("RemoveAllPrividers inside 100-frame recursive callback deadlocked")
	}
	release()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, config.WaitProviders(ctx))
}

func TestAddProviderWithContext_MutualStopDoesNotDeadlock(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	stub1 := newStubProvider(map[string]interface{}{"k": "v1"})
	stub2 := newStubProvider(map[string]interface{}{"k": "v2"})

	var mu sync.Mutex
	var stop1, stop2 func()
	enteredBoth := make(chan struct{})
	allowFinish := make(chan struct{})
	var closeOnce sync.Once
	release := func() {
		closeOnce.Do(func() {
			close(allowFinish)
		})
	}
	t.Cleanup(release)

	var enteredCount atomic.Int64
	stopReturned1 := make(chan struct{})
	stopReturned2 := make(chan struct{})

	var calls atomic.Int64
	config.OnChangedEvent(func() error {
		id := calls.Add(1)
		if enteredCount.Add(1) == 2 {
			close(enteredBoth)
		} else {
			select {
			case <-enteredBoth:
			case <-allowFinish:
				return nil
			}
		}
		mu.Lock()
		s1, s2 := stop1, stop2
		mu.Unlock()
		if id == 1 {
			s2()
			close(stopReturned1)
		} else {
			s1()
			close(stopReturned2)
		}
		<-allowFinish
		return nil
	})
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})

	s1, done1 := config.AddProviderWithContext(context.Background(), stub1)
	s2, done2 := config.AddProviderWithContext(context.Background(), stub2)
	mu.Lock()
	stop1, stop2 = s1, s2
	mu.Unlock()

	stub1.ch <- true
	stub2.ch <- true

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
	waitDone(t, done1)
	waitDone(t, done2)
}

func TestRemoveAllProviders_ClearsProviders(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	config.AddProvider(stub)

	val, err := config.String("k")
	require.NoError(t, err)
	assert.Equal(t, "v1", val)

	config.RemoveAllPrividers()
	_, err = config.String("k")
	require.ErrorIs(t, err, config.ErrKeyNotFound)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, config.WaitProviders(ctx))
}

func TestWaitProviders_NilContextReturnsError(t *testing.T) {
	//nolint:staticcheck // verify nil context guard
	err := config.WaitProviders(nil)
	require.Error(t, err)
}

func TestWaitProviders_WaitsUntilRunningCallbackExits(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	enteredCallback := make(chan struct{})
	allowFinish := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(allowFinish)
		})
	}
	t.Cleanup(release)

	var finished atomic.Bool
	config.OnChangedEvent(func() error {
		close(enteredCallback)
		<-allowFinish
		finished.Store(true)
		return nil
	})
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	config.AddProvider(stub)
	stub.ch <- true

	select {
	case <-enteredCallback:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("timed out waiting for callback")
	}

	config.RemoveAllPrividers()

	waitDoneCh := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		waitDoneCh <- config.WaitProviders(ctx)
	}()

	assert.Never(t, func() bool {
		select {
		case <-waitDoneCh:
			return true
		default:
			return false
		}
	}, 50*time.Millisecond, 5*time.Millisecond)

	release()
	select {
	case err := <-waitDoneCh:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WaitProviders")
	}
	assert.True(t, finished.Load())
}

func TestAddProvider_NilOnChangedEventDoesNotPanic(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()
	config.OnChangedEvent(nil)

	ch := make(chan bool)
	p := &unbufferedStubProvider{ch: ch, m: map[string]interface{}{"k": "v"}}
	stop, done := config.AddProviderWithContext(context.Background(), p)
	defer func() {
		stop()
		waitDone(t, done)
	}()

	select {
	case ch <- true:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out sending first notification")
	}
	select {
	case ch <- true:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out sending second notification")
	}
}

type unbufferedStubProvider struct {
	ch chan bool
	m  map[string]interface{}
}

func (u *unbufferedStubProvider) NotifyChange() chan bool {
	return u.ch
}

func (u *unbufferedStubProvider) Get(key string) (interface{}, error) {
	val, ok := u.m[key]
	if !ok {
		return nil, config.ErrKeyNotFound
	}
	return val, nil
}

func TestAddProviderWithContext_NilContextPanics(t *testing.T) {
	cleanupProviders(t)
	config.RemoveAllPrividers()

	stub := newStubProvider(map[string]interface{}{"k": "v"})
	require.PanicsWithValue(t, "config: nil context", func() {
		//nolint:staticcheck // verify nil context guard
		config.AddProviderWithContext(nil, stub)
	})
}

func TestScan_WeaklyTypedAndFallbackAndErrors(t *testing.T) {
	cleanupProviders(t)

	t.Run("weakly typed string to int", func(t *testing.T) {
		config.RemoveAllPrividers()
		fp := file.New()
		require.NoError(t, fp.LoadContent("web:\n  port: \"8080\"\n  ping: \"true\"\n"))
		config.AddProvider(fp)

		var w Web
		require.NoError(t, config.Scan("web", &w))
		assert.Equal(t, 8080, w.Port)
		assert.True(t, w.Ping)
	})

	t.Run("falls back to second provider", func(t *testing.T) {
		config.RemoveAllPrividers()
		p1 := newStubProvider(map[string]interface{}{"other": "x"})
		p2 := newStubProvider(map[string]interface{}{
			"web": map[string]interface{}{"port": 9090, "ping": true},
		})
		config.AddProvider(p1)
		config.AddProvider(p2)

		var w Web
		require.NoError(t, config.Scan("web", &w))
		assert.Equal(t, 9090, w.Port)
	})

	t.Run("missing key wraps ErrKeyNotFound", func(t *testing.T) {
		config.RemoveAllPrividers()
		fp := file.New()
		require.NoError(t, fp.LoadContent("a: 1\n"))
		config.AddProvider(fp)

		var w Web
		err := config.Scan("missing", &w)
		require.Error(t, err)
		require.ErrorIs(t, err, config.ErrKeyNotFound)
	})

	t.Run("decode error is returned", func(t *testing.T) {
		config.RemoveAllPrividers()
		fp := file.New()
		require.NoError(t, fp.LoadContent("web:\n  port: not-an-int\n"))
		config.AddProvider(fp)

		var w Web
		err := config.Scan("web", &w)
		require.Error(t, err)
	})
}

func TestConfig_ConcurrentProvidersAndScan(t *testing.T) {
	cleanupProviders(t)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	stub := newStubProvider(map[string]interface{}{
		"web": map[string]interface{}{"port": 10080, "ping": true},
		"env": "prod",
	})
	stop, done := config.AddProviderWithContext(context.Background(), stub)
	defer func() {
		stop()
		waitDone(t, done)
	}()

	const iterations = 200
	stopCh := make(chan struct{})
	var readersWg sync.WaitGroup
	var writersWg sync.WaitGroup

	writersWg.Add(1)
	go func() {
		defer writersWg.Done()
		for i := 0; i < iterations; i++ {
			config.OnChangedEvent(func() error {
				_, _ = config.String("env")
				return nil
			})
			extra := newStubProvider(map[string]interface{}{"extra": "1"})
			stopExtra, extraDone := config.AddProviderWithContext(context.Background(), extra)
			stopExtra()
			waitDone(t, extraDone)
			stub.set(map[string]interface{}{
				"web": map[string]interface{}{"port": 10081, "ping": false},
				"env": "staging",
			})
			select {
			case stub.ch <- true:
			default:
			}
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
					_, _ = config.String("env")
					_, _ = config.StringMap("web")
					var w Web
					_ = config.Scan("web", &w)
					_ = config.ScanStrict("web", &w)
				}
			}
		}()
	}

	writersWg.Wait()
	readersWg.Wait()
}

func TestAddChangeListener_MultipleListenersAndRemove(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	var mu sync.Mutex
	var order []string
	var legacyCalls, l1Calls, l2Calls atomic.Int64
	eventDone := make(chan struct{}, 8)

	config.OnChangedEvent(func() error {
		mu.Lock()
		order = append(order, "legacy")
		mu.Unlock()
		legacyCalls.Add(1)
		eventDone <- struct{}{}
		return nil
	})
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})

	removeNil := config.AddChangeListener(nil)
	removeNil()
	removeNil()

	remove1 := config.AddChangeListener(func() error {
		mu.Lock()
		order = append(order, "l1")
		mu.Unlock()
		l1Calls.Add(1)
		eventDone <- struct{}{}
		return errors.New("listener 1 error")
	})
	t.Cleanup(remove1)

	remove2 := config.AddChangeListener(func() error {
		mu.Lock()
		order = append(order, "l2")
		mu.Unlock()
		l2Calls.Add(1)
		eventDone <- struct{}{}
		return nil
	})
	t.Cleanup(remove2)

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	stop, done := config.AddProviderWithContext(context.Background(), stub)
	defer func() {
		stop()
		waitDone(t, done)
	}()

	stub.ch <- true
	for i := 0; i < 3; i++ {
		select {
		case <-eventDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for first round listeners")
		}
	}

	assert.Equal(t, int64(1), legacyCalls.Load())
	assert.Equal(t, int64(1), l1Calls.Load())
	assert.Equal(t, int64(1), l2Calls.Load())

	mu.Lock()
	firstRound := append([]string(nil), order...)
	order = nil
	mu.Unlock()

	l1Idx, l2Idx := -1, -1
	for i, name := range firstRound {
		if name == "l1" {
			l1Idx = i
		}
		if name == "l2" {
			l2Idx = i
		}
	}
	require.NotEqual(t, -1, l1Idx)
	require.NotEqual(t, -1, l2Idx)
	assert.Less(t, l1Idx, l2Idx)

	remove1()
	remove1()

	stub.ch <- true
	for i := 0; i < 2; i++ {
		select {
		case <-eventDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for second round listeners")
		}
	}

	assert.Equal(t, int64(2), legacyCalls.Load())
	assert.Equal(t, int64(1), l1Calls.Load())
	assert.Equal(t, int64(2), l2Calls.Load())

	remove2()
	stub.ch <- true
	select {
	case <-eventDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for third round legacy listener")
	}

	assert.Equal(t, int64(3), legacyCalls.Load())
	assert.Equal(t, int64(1), l1Calls.Load())
	assert.Equal(t, int64(2), l2Calls.Load())
}

func TestAddChangeListener_RemoveDoesNotStartAfterReturn(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	for round := 0; round < 20; round++ {
		entered1 := make(chan struct{})
		allow1 := make(chan struct{})
		l3Done := make(chan struct{})
		var releaseOnce sync.Once
		release := func() {
			releaseOnce.Do(func() {
				close(allow1)
			})
		}

		var l2Calls atomic.Int64
		var selfRemoveMu sync.Mutex
		var remove1 func()

		r1 := config.AddChangeListener(func() error {
			selfRemoveMu.Lock()
			fn := remove1
			selfRemoveMu.Unlock()
			fn()
			close(entered1)
			<-allow1
			return nil
		})
		selfRemoveMu.Lock()
		remove1 = r1
		selfRemoveMu.Unlock()

		remove2 := config.AddChangeListener(func() error {
			l2Calls.Add(1)
			return nil
		})

		remove3 := config.AddChangeListener(func() error {
			close(l3Done)
			return nil
		})

		stub := newStubProvider(map[string]interface{}{"k": "v1"})
		stop, done := config.AddProviderWithContext(context.Background(), stub)

		stub.ch <- true
		select {
		case <-entered1:
		case <-time.After(2 * time.Second):
			release()
			remove2()
			remove3()
			stop()
			waitDone(t, done)
			t.Fatal("timed out waiting for listener 1")
		}

		removeReturned := make(chan struct{})
		go func() {
			remove2()
			close(removeReturned)
		}()
		select {
		case <-removeReturned:
		case <-time.After(2 * time.Second):
			release()
			remove3()
			stop()
			waitDone(t, done)
			t.Fatal("remove blocked on running listener")
		}

		release()
		select {
		case <-l3Done:
		case <-time.After(2 * time.Second):
			remove3()
			stop()
			waitDone(t, done)
			t.Fatal("timed out waiting for listener 3")
		}

		assert.Equal(t, int64(0), l2Calls.Load())
		remove3()
		stop()
		waitDone(t, done)
	}
}

// TestAddChangeListener_ConcurrentRegisterRemoveNoRace verifies that concurrent
// AddChangeListener, remove, and provider notifications execute without data races
// or deadlocks. Post-remove invocation semantics are verified by
// TestAddChangeListener_RemoveDoesNotStartAfterReturn.
func TestAddChangeListener_ConcurrentRegisterRemoveNoRace(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	stub := &stubProvider{ch: make(chan bool, 128), m: map[string]interface{}{"k": "v1"}}
	stop, done := config.AddProviderWithContext(context.Background(), stub)
	defer func() {
		stop()
		waitDone(t, done)
	}()

	var firstCalledOnce sync.Once
	firstCalled := make(chan struct{})
	var totalCalls atomic.Int64
	removeFirst := config.AddChangeListener(func() error {
		totalCalls.Add(1)
		firstCalledOnce.Do(func() {
			close(firstCalled)
		})
		return nil
	})
	defer removeFirst()

	stub.ch <- true
	select {
	case <-firstCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial listener call")
	}

	const workers = 4
	const iterations = 100
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				remove := config.AddChangeListener(func() error {
					totalCalls.Add(1)
					return nil
				})
				stub.ch <- true
				remove()
				stub.ch <- true
			}
		}()
	}
	wg.Wait()

	var barrierOnce sync.Once
	barrierDone := make(chan struct{})
	removeBarrier := config.AddChangeListener(func() error {
		barrierOnce.Do(func() {
			close(barrierDone)
		})
		return nil
	})
	defer removeBarrier()

	stub.ch <- true
	select {
	case <-barrierDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for final barrier listener")
	}
	assert.Greater(t, totalCalls.Load(), int64(0))
}

func TestAddChangeListener_ReenterAddAndRemoveInsideListenerDoesNotDeadlock(t *testing.T) {
	defer goleak.VerifyNone(t)
	cleanupProviders(t)
	config.RemoveAllPrividers()

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	stop, done := config.AddProviderWithContext(context.Background(), stub)
	defer func() {
		stop()
		waitDone(t, done)
	}()

	var innerCalls atomic.Int64
	reentered := make(chan struct{})
	var removeInnerMu sync.Mutex
	var removeInner func()
	var once sync.Once

	removeOuter := config.AddChangeListener(func() error {
		once.Do(func() {
			r := config.AddChangeListener(func() error {
				innerCalls.Add(1)
				return nil
			})
			removeInnerMu.Lock()
			removeInner = r
			removeInnerMu.Unlock()
			_, _ = config.String("k")
			close(reentered)
		})
		return nil
	})
	defer removeOuter()

	stub.ch <- true
	select {
	case <-reentered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for reentrant AddChangeListener inside listener")
	}

	stub.ch <- true
	require.Eventually(t, func() bool {
		return innerCalls.Load() >= 1
	}, 2*time.Second, 5*time.Millisecond)

	removeInnerMu.Lock()
	r := removeInner
	removeInnerMu.Unlock()
	r()

	before := innerCalls.Load()
	removeAndWait := make(chan struct{})
	var removeFromListenerOnce sync.Once
	removeOuter2 := config.AddChangeListener(func() error {
		removeFromListenerOnce.Do(func() {
			r2 := config.AddChangeListener(func() error {
				return nil
			})
			r2()
			close(removeAndWait)
		})
		return nil
	})
	defer removeOuter2()

	stub.ch <- true
	select {
	case <-removeAndWait:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for AddChangeListener+remove inside listener")
	}
	assert.Equal(t, before, innerCalls.Load())
}

func TestScanStrictAndFileDecodeStrictCoexist(t *testing.T) {
	cleanupProviders(t)
	config.RemoveAllPrividers()

	type inlineTune struct {
		Tune int `yaml:"tune"`
	}
	type strictDoc struct {
		Web  Web        `yaml:"web"`
		Tune inlineTune `yaml:",inline"`
	}

	fp := file.New()
	raw := "web:\n  port: \"8080\"\n  ping: \"true\"\ntune: 7\n"
	require.NoError(t, fp.LoadContent(raw))
	config.AddProvider(fp)

	var scanWeb Web
	require.NoError(t, config.Scan("web", &scanWeb))
	assert.Equal(t, 8080, scanWeb.Port)
	assert.True(t, scanWeb.Ping)

	var strictScanWeb Web
	require.NoError(t, config.ScanStrict("web", &strictScanWeb))
	assert.Equal(t, 8080, strictScanWeb.Port)
	assert.True(t, strictScanWeb.Ping)

	var doc strictDoc
	err := fp.DecodeStrict(&doc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "into int")
	assert.Contains(t, err.Error(), "line 2")

	fp2 := file.New()
	require.NoError(t, fp2.LoadContent("web:\n  port: 8080\n  ping: true\ntune: 7\n"))
	var doc2 strictDoc
	require.NoError(t, fp2.DecodeStrict(&doc2))
	assert.Equal(t, 8080, doc2.Web.Port)
	assert.True(t, doc2.Web.Ping)
	assert.Equal(t, 7, doc2.Tune.Tune)

	var afterScanWeb Web
	require.NoError(t, config.ScanStrict("web", &afterScanWeb))
	assert.Equal(t, 8080, afterScanWeb.Port)
	contentVal, err := fp.Get("tune")
	require.NoError(t, err)
	assert.Equal(t, 7, contentVal)
	assert.Equal(t, "web:\n  port: \"8080\"\n  ping: \"true\"\ntune: 7", fp.Content())
}
