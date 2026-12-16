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

func TestAddProviders(t *testing.T) {
	t.Cleanup(config.RemoveAllPrividers)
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
	t.Cleanup(config.RemoveAllPrividers)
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
	t.Cleanup(config.RemoveAllPrividers)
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
	t.Cleanup(config.RemoveAllPrividers)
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
	t.Cleanup(config.RemoveAllPrividers)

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
	t.Cleanup(config.RemoveAllPrividers)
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

	envStop := config.AddProviderWithContext(context.Background(), env.New())
	defer envStop()

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	stop := config.AddProviderWithContext(context.Background(), stub)

	stub.ch <- true
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for change event")
	}
	assert.Equal(t, int64(1), count.Load())

	stop()

	select {
	case stub.ch <- true:
	default:
	}

	assert.Never(t, func() bool {
		return count.Load() > 1
	}, 50*time.Millisecond, 5*time.Millisecond)
}

func TestAddProviderWithContext_ParentContextCancelStops(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Cleanup(config.RemoveAllPrividers)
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
	_ = config.AddProviderWithContext(ctx, stub)

	stub.ch <- true
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for change event")
	}

	cancel()
	select {
	case stub.ch <- true:
	default:
	}
}

func TestAddProviderWithContext_ExternalStopWaitsForRunningCallback(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Cleanup(config.RemoveAllPrividers)
	config.RemoveAllPrividers()

	inCallback := make(chan struct{})
	allowFinish := make(chan struct{})
	var finished atomic.Bool
	var calls atomic.Int64

	config.OnChangedEvent(func() error {
		if calls.Add(1) == 1 {
			close(inCallback)
			<-allowFinish
			finished.Store(true)
		}
		return nil
	})
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	stop := config.AddProviderWithContext(context.Background(), stub)

	stub.ch <- true
	select {
	case <-inCallback:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for callback entry")
	}

	stopDone := make(chan struct{})
	go func() {
		stop()
		close(stopDone)
	}()

	assert.Never(t, func() bool {
		select {
		case <-stopDone:
			return true
		default:
			return false
		}
	}, 50*time.Millisecond, 5*time.Millisecond)

	close(allowFinish)
	select {
	case <-stopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stop")
	}
	assert.True(t, finished.Load())

	select {
	case stub.ch <- true:
	default:
	}
	assert.Never(t, func() bool {
		return calls.Load() > 1
	}, 50*time.Millisecond, 5*time.Millisecond)
}

func TestRemoveAllProviders_InsideCallbackDoesNotDeadlock(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Cleanup(config.RemoveAllPrividers)
	config.RemoveAllPrividers()

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	removeReturned := make(chan struct{})
	allowReturn := make(chan struct{})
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
		t.Fatal("RemoveAllPrividers inside OnChangedEvent deadlocked")
	}
	close(allowReturn)

	select {
	case stub.ch <- true:
	default:
	}

	assert.Never(t, func() bool {
		return calls.Load() > 1
	}, 50*time.Millisecond, 5*time.Millisecond)
}

func TestRemoveAllProviders_ClearsProviders(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Cleanup(config.RemoveAllPrividers)
	config.RemoveAllPrividers()

	stub := newStubProvider(map[string]interface{}{"k": "v1"})
	config.AddProvider(stub)

	val, err := config.String("k")
	require.NoError(t, err)
	assert.Equal(t, "v1", val)

	config.RemoveAllPrividers()
	_, err = config.String("k")
	require.ErrorIs(t, err, config.ErrKeyNotFound)
}

func TestAddProvider_NilOnChangedEventDoesNotPanic(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Cleanup(config.RemoveAllPrividers)
	config.RemoveAllPrividers()
	config.OnChangedEvent(nil)

	ch := make(chan bool)
	p := &unbufferedStubProvider{ch: ch, m: map[string]interface{}{"k": "v"}}
	stop := config.AddProviderWithContext(context.Background(), p)
	defer stop()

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
	t.Cleanup(config.RemoveAllPrividers)
	config.RemoveAllPrividers()

	stub := newStubProvider(map[string]interface{}{"k": "v"})
	require.PanicsWithValue(t, "config: nil context", func() {
		//nolint:staticcheck // verify nil context guard
		config.AddProviderWithContext(nil, stub)
	})
}

func TestScan_WeaklyTypedAndFallbackAndErrors(t *testing.T) {
	t.Cleanup(config.RemoveAllPrividers)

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
	t.Cleanup(config.RemoveAllPrividers)
	t.Cleanup(func() {
		config.OnChangedEvent(nil)
	})
	config.RemoveAllPrividers()

	stub := newStubProvider(map[string]interface{}{
		"web": map[string]interface{}{"port": 10080, "ping": true},
		"env": "prod",
	})
	stop := config.AddProviderWithContext(context.Background(), stub)
	defer stop()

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
			stopExtra := config.AddProviderWithContext(context.Background(), extra)
			stopExtra()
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
