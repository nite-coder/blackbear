package file

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/nite-coder/blackbear/pkg/cast"
	"github.com/nite-coder/blackbear/pkg/config"
	"go.yaml.in/yaml/v4"
)

type ConfigType string

const (
	ConfigTypeYAML ConfigType = "yaml"
	ConfigTypeJSON ConfigType = "json"

	// DefaultWatchDebounce is the default trailing quiet period used by Watch.
	DefaultWatchDebounce = 2 * time.Second
)

type watchState uint8

const (
	watchIdle watchState = iota
	watchRunning
	watchStopped
)

// WatchOptions configures FileProvider.Watch.
type WatchOptions struct {
	// Debounce is the trailing quiet period after the last matching event before reloading.
	// Non-positive values default to DefaultWatchDebounce.
	Debounce time.Duration
	// Logger receives watch errors when non-nil.
	Logger *slog.Logger
	// OnError is called whenever a watcher or reload error occurs, if non-nil.
	OnError func(error)
}

type FileProvider struct {
	rwMutex     sync.RWMutex
	loadMu      sync.Mutex
	watchMu     sync.Mutex
	eventMu     sync.Mutex
	cbMu        sync.Mutex
	content     []byte
	contentHash string
	configPath  string
	configName  string
	configType  ConfigType
	paths       []string
	cache       map[string]interface{}
	eventChan   chan bool
	eventClosed bool
	watchState  watchState
	doneChan    chan struct{}
}

func New() *FileProvider {
	return &FileProvider{
		content:    []byte{},
		configName: "app.yml",
		configType: ConfigTypeYAML,
		cache:      map[string]interface{}{},
		eventChan:  make(chan bool, 1),
		doneChan:   make(chan struct{}),
	}
}

func (p *FileProvider) Content() string {
	p.rwMutex.RLock()
	defer p.rwMutex.RUnlock()
	return string(p.content)
}

// NotifyChange return a channel and notify you when file be changed.
func (p *FileProvider) NotifyChange() chan bool {
	return p.eventChan
}

// Done returns a channel that is closed after the watcher goroutine has exited.
func (p *FileProvider) Done() <-chan struct{} {
	return p.doneChan
}

// ConfigName return config file name.  The default config file name is "app.yml"
func (p *FileProvider) ConfigName() string {
	p.rwMutex.RLock()
	defer p.rwMutex.RUnlock()
	return p.configName
}

// SetConfigName set a config file name.  The default config file name is "app.yml"
func (p *FileProvider) SetConfigName(configName string) {
	p.rwMutex.Lock()
	defer p.rwMutex.Unlock()
	if len(p.configName) == 0 {
		return
	}
	p.configName = configName
}

// ConfigType set the config encoding type.  Default is "YAML".  `YAML`, `JSON` are supported
func (p *FileProvider) ConfigType() ConfigType {
	p.rwMutex.RLock()
	defer p.rwMutex.RUnlock()
	return p.configType
}

// SetConfigType set the config encoding type.  Default is "YAML".  `YAML`, `JSON` are supported
func (p *FileProvider) SetConfigType(configType ConfigType) {
	p.rwMutex.Lock()
	defer p.rwMutex.Unlock()
	p.configType = configType
}

// AddPath adds a path to look for config file.  Please don't include filename. Directory only
func (p *FileProvider) AddPath(path string) {
	p.rwMutex.Lock()
	defer p.rwMutex.Unlock()
	p.paths = append(p.paths, path)
}

// Load initialize this package. It will load config into cache and get ready to work.  However,
// if the config file was not found, `ErrFileNotFound` will be returned
func (p *FileProvider) Load() error {
	_, err := p.load()
	return err
}

func (p *FileProvider) load() (bool, error) {
	p.loadMu.Lock()
	defer p.loadMu.Unlock()

	p.rwMutex.RLock()
	configPath := p.configPath
	p.rwMutex.RUnlock()

	if len(configPath) == 0 {
		var err error
		configPath, err = p.getConfigPath()
		if err != nil {
			return false, err
		}
	}

	rawContent, err := os.ReadFile(filepath.Clean(configPath))
	if err != nil {
		return false, fmt.Errorf("config: read file error: %w", err)
	}

	newHash := hashBytes(rawContent)

	p.rwMutex.RLock()
	oldHash := p.contentHash
	configType := p.configType
	p.rwMutex.RUnlock()

	if len(oldHash) > 0 && oldHash == newHash {
		return false, nil
	}

	newCache, err := decodeToMap(configType, rawContent)
	if err != nil {
		return false, err
	}

	p.rwMutex.Lock()
	p.content = rawContent
	p.contentHash = newHash
	p.cache = newCache
	p.rwMutex.Unlock()

	return true, nil
}

// LoadContent reads the content as config file
func (p *FileProvider) LoadContent(content string) error {
	p.loadMu.Lock()
	defer p.loadMu.Unlock()

	rawContent := []byte(strings.TrimSpace(content))

	p.rwMutex.RLock()
	configType := p.configType
	p.rwMutex.RUnlock()

	newCache, err := decodeToMap(configType, rawContent)
	if err != nil {
		return err
	}

	p.rwMutex.Lock()
	p.content = rawContent
	p.contentHash = hashBytes(rawContent)
	p.cache = newCache
	p.rwMutex.Unlock()

	return nil
}

func hashBytes(data []byte) string {
	hasher := sha256.New()
	hasher.Write(data)
	return base64.URLEncoding.EncodeToString(hasher.Sum(nil))
}

func decodeToMap(configType ConfigType, content []byte) (map[string]interface{}, error) {
	newCache := map[string]interface{}{}
	switch configType {
	case ConfigTypeYAML:
		if err := yaml.Unmarshal(content, &newCache); err != nil {
			return nil, fmt.Errorf("config: yaml unmarshal failed. err: %w", err)
		}
	case ConfigTypeJSON:
		if err := json.Unmarshal(content, &newCache); err != nil {
			return nil, fmt.Errorf("config: json unmarshal failed. err: %w", err)
		}
	default:
		return nil, config.ErrConfigTypeNotSupport
	}

	if newCache == nil {
		newCache = map[string]interface{}{}
	}
	return newCache, nil
}

func (p *FileProvider) addDefaultPathsLocked() error {
	wd, err := os.Getwd()
	if err != nil {
		return err
	}

	p.paths = append(p.paths, filepath.Join(wd, "config"), wd)

	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	exeDir := filepath.Dir(exePath)
	p.paths = append(p.paths, filepath.Join(exeDir, "config"), exeDir)
	return nil
}

func (p *FileProvider) getConfigPath() (string, error) {
	p.rwMutex.Lock()
	if len(p.paths) == 0 {
		if err := p.addDefaultPathsLocked(); err != nil {
			p.rwMutex.Unlock()
			return "", err
		}
	}
	paths := append([]string(nil), p.paths...)
	configName := p.configName
	p.rwMutex.Unlock()

	configPath := ""
	for idx, path := range paths {
		if len(path) == 0 {
			continue
		}

		configPath = filepath.Clean(filepath.Join(path, configName))
		_, err := os.Stat(configPath)

		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if (idx + 1) == len(paths) {
					return "", fmt.Errorf("%w.  Directories are %v, ConfigName is %s", config.ErrFileNotFound, paths, configName)
				}

				continue
			}

			return "", err
		}

		return configPath, nil
	}

	return "", fmt.Errorf("%w.  Directories are %v, ConfigName is %s", config.ErrFileNotFound, paths, configName)
}

func (p *FileProvider) Get(key string) (interface{}, error) {
	p.rwMutex.RLock()
	defer p.rwMutex.RUnlock()

	if len(key) == 0 {
		return p.cache, nil
	}

	var lastOne, found bool
	keys := strings.Split(key, ".")
	var temp interface{}

	temp = p.cache

	for idx, key := range keys {
		if idx == len(keys)-1 {
			lastOne = true
		}

		if temp == nil {
			return nil, config.ErrKeyNotFound
		}

		myMap, ok := temp.(map[string]interface{})

		if ok {
			temp, found = myMap[key]

			if !found {
				return nil, config.ErrKeyNotFound
			}

			if lastOne {
				return temp, nil
			}

			continue

		}

		myArray, ok := temp.([]interface{})

		if ok {
			arIdx, err := cast.ToInt(key)

			if err != nil {
				return nil, config.ErrKeyNotFound
			}

			if arIdx >= len(myArray) {
				return nil, config.ErrKeyNotFound
			}

			temp = myArray[arIdx]

			if lastOne {
				return temp, nil
			}

			continue
		}

		if temp != nil {
			return temp, nil
		}
	}

	return nil, config.ErrKeyNotFound
}

// Watch watches the directory of the resolved config file and reloads it on matching changes
// until ctx is canceled, the watched directory is removed, the watcher errors, or the returned
// stop function is called. Passing a nil ctx returns an error. The returned stop function cancels
// watching immediately without waiting; wait on Done() outside any callback for the watcher
// goroutine to exit.
func (p *FileProvider) Watch(ctx context.Context, opts WatchOptions) (func(), error) {
	if ctx == nil {
		return nil, errors.New("config: nil context")
	}

	configPath, err := p.getConfigPath()
	if err != nil {
		return nil, err
	}

	p.watchMu.Lock()
	defer p.watchMu.Unlock()

	switch p.watchState {
	case watchRunning:
		return nil, errors.New("config: file watcher already running")
	case watchStopped:
		return nil, errors.New("config: file watcher already stopped")
	case watchIdle:
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	watchDir := filepath.Dir(configPath)
	if err := watcher.Add(watchDir); err != nil {
		_ = watcher.Close()
		return nil, err
	}

	p.rwMutex.Lock()
	p.configPath = configPath
	p.rwMutex.Unlock()

	debounce := effectiveDebounce(opts.Debounce)

	watchCtx, cancel := context.WithCancel(ctx)
	p.watchState = watchRunning

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			p.cbMu.Lock()
			cancel()
			p.cbMu.Unlock()
		})
	}

	go p.watchLoop(watchCtx, watcher, watchDir, filepath.Base(configPath), debounce, opts)

	return stop, nil
}

// WatchConfig starts watching the config file using a background context and default options.
func (p *FileProvider) WatchConfig() error {
	_, err := p.Watch(context.Background(), WatchOptions{})
	return err
}

func effectiveDebounce(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultWatchDebounce
	}
	return d
}

func (p *FileProvider) watchLoop(
	ctx context.Context,
	watcher *fsnotify.Watcher,
	watchDir string,
	targetName string,
	debounce time.Duration,
	opts WatchOptions,
) {
	defer close(p.doneChan)
	defer func() {
		p.watchMu.Lock()
		p.watchState = watchStopped
		p.watchMu.Unlock()
		p.closeEventChan()
		_ = watcher.Close()
	}()

	var timer *time.Timer
	var timerC <-chan time.Time
	defer func() {
		if timer != nil {
			stopAndDrainTimer(timer)
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			if isWatchedDirRemoved(event, watchDir) {
				p.reportWatchError(ctx, opts, fmt.Errorf("config: watch directory removed: %s", watchDir))
				return
			}
			if !isWatchedEvent(event, targetName) {
				continue
			}
			if timer == nil {
				timer = time.NewTimer(debounce)
			} else {
				stopAndDrainTimer(timer)
				timer.Reset(debounce)
			}
			timerC = timer.C
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			p.reportWatchError(ctx, opts, err)
			return
		case <-timerC:
			timerC = nil
			changed, err := p.load()
			if err != nil {
				p.reportWatchError(ctx, opts, err)
				continue
			}
			if changed {
				p.emitChange(ctx)
			}
		}
	}
}

func stopAndDrainTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func isWatchedDirRemoved(event fsnotify.Event, watchDir string) bool {
	if !event.Has(fsnotify.Remove) && !event.Has(fsnotify.Rename) {
		return false
	}
	return filepath.Clean(event.Name) == watchDir
}

func isWatchedEvent(event fsnotify.Event, targetName string) bool {
	if !event.Has(fsnotify.Write) && !event.Has(fsnotify.Create) && !event.Has(fsnotify.Rename) && !event.Has(fsnotify.Remove) {
		return false
	}
	base := filepath.Base(event.Name)
	return base == targetName || base == "..data"
}

func (p *FileProvider) reportWatchError(ctx context.Context, opts WatchOptions, err error) {
	p.cbMu.Lock()
	if ctx.Err() != nil {
		p.cbMu.Unlock()
		return
	}
	logger := opts.Logger
	onError := opts.OnError
	p.cbMu.Unlock()

	if logger != nil {
		logger.Error("config watch error", "error", err)
	}
	if onError != nil {
		onError(err)
	}
}

func (p *FileProvider) emitChange(ctx context.Context) {
	p.eventMu.Lock()
	defer p.eventMu.Unlock()

	if p.eventClosed || ctx.Err() != nil {
		return
	}

	select {
	case p.eventChan <- true:
	case <-ctx.Done():
	default:
	}
}

func (p *FileProvider) closeEventChan() {
	p.eventMu.Lock()
	if !p.eventClosed {
		p.eventClosed = true
		close(p.eventChan)
	}
	p.eventMu.Unlock()
}
